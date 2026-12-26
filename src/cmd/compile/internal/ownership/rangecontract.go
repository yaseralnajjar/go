// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
	"math"
	"slices"
)

// An encoder may reject invalid arguments before acquiring storage.
// Discharge that edge at every call, including calls across packages.
// Keep an independent entry check before any use of the interval.
func recordRanges(pkg *ir.Package, funcs []*ir.Func) {
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if !concreteBody(fn) || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 {
				continue
			}
			fact := pkg.OwnershipSummaries[fn]
			if !fact.AppendWriter && !ownsString(fn) {
				continue
			}
			r := entryRange(fn)
			if r == nil && ownsString(fn) {
				r = builderInputRange(fn)
			}
			if r == nil {
				continue
			}
			fact.IntRange = r
			if !validRange(fn, fact) && !(fact.AppendWriter && validAppendWriter(fn, fact, true)) {
				continue
			}
			if !r.StringBytes && fn.Body[0].Op() == ir.OIF {
				fn.Body = fn.Body[1:]
			}
			saveSummary(pkg, fn, fact)
		}
	})
}

func validRange(fn *ir.Func, fact ir.OwnershipSummary) bool {
	sig := fn.Type()
	r := fact.IntRange
	if fact.Result != freshResult || fact.MinLength != 0 || !freshStringType(sig) || sig.HasShape() {
		return false
	}
	if r != nil && r.StringBytes {
		return r.Length == 0 && r.Low == 0 && r.High >= 0 && r.High < maxOwnedBytes && r.Param >= 0 && r.Param < sig.NumParams() && sig.Param(r.Param).Type.IsString()
	}
	if r != nil && r.Length != 0 {
		return r.Low == 0 && r.High == math.MaxInt64 && r.Length > 0 && r.Length <= sig.NumParams() && sig.Param(r.Length-1).Type.IsString() &&
			r.Param >= 0 && r.Param < sig.NumParams() && sig.Param(r.Param).Type == types.Types[types.TINT]
	}
	return validIntRange(sig, r)
}

func validIntRange(sig *types.Type, r *ir.OwnershipRange) bool {
	return r != nil && !r.StringBytes && r.Length == 0 && r.Param >= 0 && r.Param < sig.NumParams() && sig.Param(r.Param).Type == types.Types[types.TINT] &&
		r.Low > 0 && r.Low <= r.High
}

func entryRange(fn *ir.Func) *ir.OwnershipRange {
	var param ir.Node
	var lo, hi int64
	switch first := fn.Body[0].(type) {
	case *ir.IfStmt:
		// if p < low || p > high { panic("...") }
		cond, ok := first.Cond.(*ir.LogicalExpr)
		if !ok || cond.Op() != ir.OOROR || len(first.Init()) != 0 || len(cond.Init()) != 0 ||
			len(first.Body) != 1 || len(first.Else) != 0 {
			return nil
		}
		fail, ok := first.Body[0].(*ir.UnaryExpr)
		if !ok || fail.Op() != ir.OPANIC || len(fail.Init()) != 0 {
			return nil
		}
		message, ok := fail.X.(*ir.ConvExpr)
		if !ok || message.Op() != ir.OCONVIFACE || len(message.Init()) != 0 || !ir.IsConst(message.X, constant.String) || len(message.X.Init()) != 0 {
			return nil
		}
		if r := entryProduct(fn, cond); r != nil {
			return r
		}
		left, okL := cond.X.(*ir.BinaryExpr)
		right, okR := cond.Y.(*ir.BinaryExpr)
		if !okL || !okR || left.Op() != ir.OLT || right.Op() != ir.OGT || left.X != right.X ||
			len(left.Init()) != 0 || len(right.Init()) != 0 || len(left.Y.Init()) != 0 || len(right.Y.Init()) != 0 {
			return nil
		}
		param, lo, hi = left.X, bound(left.Y, -1), bound(right.Y, -1)
	case *ir.ReturnStmt:
		// A direct wrapper may forward the same parameter at another ordinal.
		if len(fn.Body) != 1 || len(first.Init()) != 0 || len(first.Results) != 1 {
			return nil
		}
		target := directTarget(first.Results[0])
		if target == nil {
			return nil
		}
		r := typecheck.Target.OwnershipSummaries[target].IntRange
		call := first.Results[0].(*ir.CallExpr)
		if r == nil || len(call.Init()) != 0 || call.GoDefer || len(call.Args) <= r.Param {
			return nil
		}
		if r.Length != 0 {
			if r.Length < 1 || r.Length > len(call.Args) {
				return nil
			}
			n, s := rangeParam(fn, call.Args[r.Param]), rangeParam(fn, call.Args[r.Length-1])
			if n < 0 || s < 0 {
				return nil
			}
			return productRange(n, s)
		}
		if r.StringBytes {
			if i := rangeParam(fn, call.Args[r.Param]); i >= 0 {
				return &ir.OwnershipRange{Param: i, High: r.High, StringBytes: true}
			}
			return nil
		}
		param, lo, hi = call.Args[r.Param], r.Low, r.High
	default:
		return nil
	}
	if i := rangeParam(fn, param); i >= 0 {
		return &ir.OwnershipRange{Param: i, Low: lo, High: hi}
	}
	return nil
}

func rangeParam(fn *ir.Func, param ir.Node) int {
	p, ok := param.(*ir.Name)
	if !ok || p.Class != ir.PPARAM || p.Curfn != fn || p.IsClosureVar() || ir.Reassigned(p) {
		return -1
	}
	for i, f := range fn.Type().Params() {
		if f.Nname == p {
			return i
		}
	}
	return -1
}

// Recognize the overflow guard before deleting any source operation.
// Both length reads must refer to the same unchanged string parameter.
// The nested comparison skips division for an empty string.
func entryProduct(fn *ir.Func, cond *ir.LogicalExpr) *ir.OwnershipRange {
	// n < 0 || len(s) > 0 && n > MaxInt / len(s)
	neg, ok := cond.X.(*ir.BinaryExpr)
	if !ok || neg.Op() != ir.OLT || len(neg.Init()) != 0 || !integerLiteral(neg.Y, 0) {
		return nil
	}
	and, ok := cond.Y.(*ir.LogicalExpr)
	if !ok || and.Op() != ir.OANDAND || len(and.Init()) != 0 {
		return nil
	}
	nonempty, a := and.X.(*ir.BinaryExpr)
	overflow, b := and.Y.(*ir.BinaryExpr)
	if !a || !b || nonempty.Op() != ir.OGT || overflow.Op() != ir.OGT || len(nonempty.Init()) != 0 || len(overflow.Init()) != 0 ||
		!integerLiteral(nonempty.Y, 0) || overflow.X != neg.X {
		return nil
	}
	div, ok := overflow.Y.(*ir.BinaryExpr)
	if !ok || div.Op() != ir.ODIV || len(div.Init()) != 0 || len(div.X.Init()) != 0 || bound(div.X, -1) != math.MaxInt64 {
		return nil
	}
	x, a := nonempty.X.(*ir.UnaryExpr)
	y, b := div.Y.(*ir.UnaryExpr)
	if !a || !b || x.Op() != ir.OLEN || y.Op() != ir.OLEN || len(x.Init()) != 0 || len(y.Init()) != 0 || x.X != y.X || !x.X.Type().IsString() {
		return nil
	}
	n, s := rangeParam(fn, neg.X), rangeParam(fn, x.X)
	if n < 0 || s < 0 {
		return nil
	}
	return productRange(n, s)
}

func productRange(n, s int) *ir.OwnershipRange {
	return &ir.OwnershipRange{Param: n, Length: s + 1, High: math.MaxInt64}
}

func rangeGuard(fn *ir.Func, r *ir.OwnershipRange) ir.Node {
	p := fn.Type().Param(r.Param).Nname.(*ir.Name)
	pos := p.Pos()
	if r.StringBytes {
		invalid := ir.NewBinaryExpr(pos, ir.OGT, ir.NewUnaryExpr(pos, ir.OLEN, p), ir.NewInt(pos, r.High))
		trap := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false)
		return typecheck.Stmt(ir.NewIfStmt(pos, invalid, ir.Nodes{trap}, nil))
	}
	low := ir.NewBinaryExpr(pos, ir.OLT, p, ir.NewInt(pos, r.Low))
	var high ir.Node = ir.NewBinaryExpr(pos, ir.OGT, p, ir.NewInt(pos, r.High))
	if r.Length != 0 {
		s := fn.Type().Param(r.Length - 1).Nname.(*ir.Name)
		nonempty := ir.NewBinaryExpr(pos, ir.OGT, ir.NewUnaryExpr(pos, ir.OLEN, s), ir.NewInt(pos, 0))
		limit := ir.NewBinaryExpr(pos, ir.ODIV, ir.NewInt(pos, r.High), ir.NewUnaryExpr(pos, ir.OLEN, s))
		// The left side of && checks this same immutable header.
		limit.SetBounded(true)
		high = ir.NewLogicalExpr(pos, ir.OANDAND, nonempty, ir.NewBinaryExpr(pos, ir.OGT, p, limit))
	}
	invalid := ir.NewLogicalExpr(pos, ir.OOROR, low, high)
	trap := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false)
	return typecheck.Stmt(ir.NewIfStmt(pos, invalid, ir.Nodes{trap}, nil))
}

// An unknown lower bound is -1. Negative values are never sufficient
// for an argument contract. An unknown upper bound is MaxInt64.
type intLimit struct {
	x         *ir.Name
	low, high int64
	nonzero   bool
}

// Excluding zero allows negative divisors. Keep this fact separate
// from the nonnegative intervals used for argument contracts.
func (c *checker) excludeZero(v ir.Node) {
	x, ok := v.(*ir.Name)
	if !ok || x.Curfn != c.fn || x.IsClosureVar() || !x.Type().IsInteger() || c.rangeBounds[x] == nil && ir.Reassigned(x) {
		return
	}
	c.intLimits = append(c.intLimits, intLimit{x: x, low: -1, high: math.MaxInt64, nonzero: true})
}

// A fresh range binding is stable within one iteration if the range
// itself is its only definition. The general ir.Reassigned predicate
// counts the range assignment too. The oracle instead checks writes
// against the defining node, including writes through closure captures.
// The enclosing block discards these limits at the backedge.
func stableIntegerBinding(x *ir.Name, inputs *boundInputs) bool {
	r, ok := x.Defn.(*ir.RangeStmt)
	if !ok {
		return inputs.unchanged(x)
	}
	if !r.Def || !r.DistinctVars || r.Key != x && r.Value != x ||
		x.Class != ir.PAUTO || x.Curfn == nil || x.Addrtaken() || x.IsClosureVar() || !x.Type().IsInteger() {
		return false
	}
	var writes ir.ReassignOracle
	writes.Init(x.Curfn)
	return !writes.Reassigned(x)
}

// ordered has already normalized the direction of the comparison.
// Facts expire at the same branch join as the slice bounds.
func (c *checker) intLimit(v ir.Node, k int64, lower, strict bool) {
	// A widening conversion with unchanged signedness preserves
	// order. A narrowed value may satisfy the test after wrapping.
	if conv, ok := v.(*ir.ConvExpr); ok && (conv.Op() == ir.OCONV || conv.Op() == ir.OCONVNOP) && len(conv.Init()) == 0 {
		from, to := conv.X.Type(), conv.Type()
		if from.IsInteger() && to.IsInteger() && from.IsSigned() == to.IsSigned() && from.Size() <= to.Size() {
			v = conv.X
		}
	}
	// A validated induction variable is stable in the loop body even
	// though the post statement changes it on the next iteration.
	x, ok := v.(*ir.Name)
	if !ok || x.Curfn != c.fn || x.IsClosureVar() || !x.Type().IsInteger() || !slices.Contains(c.indices, indexFact{x, nil}) && !stableIntegerBinding(x, c.boundInputs) {
		return
	}
	f := intLimit{x: x, low: -1, high: math.MaxInt64}
	if lower {
		if strict && k < math.MaxInt64 {
			k++
		}
		f.low = k
	} else {
		if strict {
			k--
		}
		// An upper bound established by a representable constant
		// also proves the full interval for an unsigned operand. Do
		// not infer an interval from its type alone: a uint64 can
		// exceed the sentinel MaxInt64 used for an unknown maximum.
		if x.Type().IsUnsigned() {
			f.low = 0
		}
		f.high = k
	}
	c.intLimits = append(c.intLimits, f)
}

// Use only facts about this exact immutable parameter or local. Range
// keys have already passed the write check in indexFacts.
func (c *checker) integerBounds(v ir.Node) (low, high int64) {
	if k := bound(v, -1); k >= 0 {
		return k, k
	}
	x, ok := v.(*ir.Name)
	if !ok || !x.Type().IsInteger() {
		return -1, math.MaxInt64
	}
	low, high = -1, math.MaxInt64
	if r := typecheck.Target.OwnershipSummaries[c.fn].IntRange; r != nil && x == c.fn.Type().Param(r.Param).Nname {
		low, high = r.Low, r.High
	} else if n := bound(c.rangeBounds[x], -1); n > 0 {
		low, high = 0, n-1
	}
	for _, f := range c.intLimits {
		if f.x == x {
			low = max(low, f.low)
			high = min(high, f.high)
		}
	}
	return
}

// expressionBounds extends integerBounds to one operation on two
// nonnegative machine integers. Treat a possible wrap as unknown.
func (c *checker) expressionBounds(v ir.Node) (low, high int64) {
	expr, ok := v.(*ir.BinaryExpr)
	if !ok || expr.Op() != ir.OADD && expr.Op() != ir.OSUB || expr.Type() != types.Types[types.TINT] || len(expr.Init()) != 0 {
		return c.integerBounds(v)
	}
	a, b := c.integerBounds(expr.X)
	d, e := c.integerBounds(expr.Y)
	if a < 0 || a > b || d < 0 || d > e {
		return -1, math.MaxInt64
	}
	if expr.Op() == ir.OSUB {
		// Subtracting two nonnegative ints cannot wrap.
		return a - e, b - d
	}
	if b > math.MaxInt64-e {
		return -1, math.MaxInt64
	}
	return a + d, b + e
}

func (c *checker) provesRange(v ir.Node, r *ir.OwnershipRange) bool {
	low, high := c.expressionBounds(v)
	return r.Low <= low && low <= high && high <= r.High
}

// Narrowing can turn a nonzero integer into zero.
func divisorSource(v ir.Node) ir.Node {
	if conv, ok := v.(*ir.ConvExpr); ok && (conv.Op() == ir.OCONVNOP || conv.Op() == ir.OCONV) &&
		conv.Type().IsInteger() && conv.X.Type().IsInteger() && conv.Type().Size() >= conv.X.Type().Size() {
		return conv.X
	}
	return v
}

func (c *checker) knownNonzero(v ir.Node) bool {
	v = divisorSource(v)
	if x, ok := v.(*ir.Name); ok {
		for _, f := range c.intLimits {
			if f.x == x && f.nonzero {
				return true
			}
		}
	}
	low, high := c.integerBounds(v)
	return low > 0 && low <= high || high < 0
}

func (c *checker) checkRange(call *ir.CallExpr, fn *ir.Func, r *ir.OwnershipRange, deferred bool) {
	if !deferred && r.Param < len(call.Args) {
		arg := call.Args[r.Param]
		proof := c.contractCalls[call]
		if r.StringBytes {
			if size := stringSize(c.fn, arg); size.high >= 0 && size.high <= r.High || c.boundedText[call] == arg {
				proof.target, proof.operand = fn, arg
				c.contractCalls[call] = proof
			} else {
				reject(call, "cannot prove the required upper bound on string length")
			}
			return
		}
		allowed := *r
		if r.Length != 0 {
			if r.Length < 1 || r.Length > len(call.Args) {
				reject(call, "missing string length operand")
				return
			}
			proof.text = call.Args[r.Length-1]
			// All checked strings fit in one allocation. For a literal
			// we can prove a tighter bound, including length zero.
			size := int64(maxOwnedBytes)
			if v := ir.StaticValue(proof.text); ir.IsConst(v, constant.String) {
				size = int64(len(ir.StringVal(v)))
			}
			allowed.High /= max(1, size)
		}
		if c.provesRange(arg, &allowed) || c.provesRange(ir.StaticValue(arg), &allowed) || c.forwardsProduct(proof.text, arg) {
			proof.target, proof.operand = fn, arg
			c.contractCalls[call] = proof
			return
		}
	}
	reject(call, "cannot prove required integer argument range")
}

// A forwarding call may rely on the same input relation even when
// neither argument has a useful independent constant bound.
func (c *checker) forwardsProduct(text, count ir.Node) bool {
	if text == nil {
		return false
	}
	r := typecheck.Target.OwnershipSummaries[c.fn].IntRange
	return r != nil && r.Length > 0 && c.fn.Type().Param(r.Length-1).Nname == text && c.fn.Type().Param(r.Param).Nname == count
}

// A failed entry contract cannot abandon an allocation. Check the
// complete guard again after inlining, including both parameter ordinals.
func (a *fixedAudit) rangeFailure(n, parent ir.Node) bool {
	fn := a.viewCaller
	if fn == nil || len(fn.Body) == 0 || fn.Body[0] != parent || a.statements[n] != parent {
		return false
	}
	guard, ok := parent.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Body) != 1 || guard.Body[0] != n || len(guard.Else) != 0 {
		return false
	}
	call, ok := n.(*ir.CallExpr)
	if !ok || borrowRuntimeCall(call) != "ownershipFatal" || len(call.Args) != 0 || len(call.Init()) != 0 || call.GoDefer || call.IsDDD {
		return false
	}
	r := typecheck.Target.OwnershipSummaries[fn].IntRange
	if r != nil && r.StringBytes {
		return matchesStringLimit(fn, guard.Cond, r)
	}
	cond, ok := guard.Cond.(*ir.LogicalExpr)
	if !ok || cond.Op() != ir.OOROR || len(cond.Init()) != 0 {
		return false
	}
	observed := entryProduct(fn, cond)
	return observed != nil && r != nil && *observed == *r
}

// A requirement on one immutable input cannot justify a check on a
// different parameter, a different byte limit or a later header.
func matchesStringLimit(fn *ir.Func, cond ir.Node, r *ir.OwnershipRange) bool {
	cmp, ok := cond.(*ir.BinaryExpr)
	if !ok || cmp.Op() != ir.OGT || len(cmp.Init()) != 0 || len(cmp.Y.Init()) != 0 || bound(cmp.Y, -1) != r.High {
		return false
	}
	length, ok := cmp.X.(*ir.UnaryExpr)
	return ok && length.Op() == ir.OLEN && len(length.Init()) == 0 && length.X.Type().IsString() && r.Param >= 0 && rangeParam(fn, length.X) == r.Param
}
