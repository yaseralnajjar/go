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
			if r == nil {
				continue
			}
			fact.IntRange = r
			if !validRange(fn, fact) && !(fact.AppendWriter && validAppendWriter(fn, fact, true)) {
				continue
			}
			if fn.Body[0].Op() == ir.OIF {
				fn.Body = fn.Body[1:]
			}
			saveSummary(pkg, fn, fact)
		}
	})
}

func validRange(fn *ir.Func, fact ir.OwnershipSummary) bool {
	sig := fn.Type()
	r := fact.IntRange
	return fact.Result == freshResult && fact.MinLength == 0 && freshStringType(sig) && !sig.HasShape() && validIntRange(sig, r)
}

func validIntRange(sig *types.Type, r *ir.OwnershipRange) bool {
	return r != nil && r.Param >= 0 && r.Param < sig.NumParams() && sig.Param(r.Param).Type == types.Types[types.TINT] &&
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
		left, okL := cond.X.(*ir.BinaryExpr)
		right, okR := cond.Y.(*ir.BinaryExpr)
		if !okL || !okR || left.Op() != ir.OLT || right.Op() != ir.OGT || left.X != right.X ||
			len(left.Init()) != 0 || len(right.Init()) != 0 || len(left.Y.Init()) != 0 || len(right.Y.Init()) != 0 {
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
		param, lo, hi = call.Args[r.Param], r.Low, r.High
	default:
		return nil
	}
	p, ok := param.(*ir.Name)
	if !ok || p.Class != ir.PPARAM || p.Curfn != fn || p.IsClosureVar() || ir.Reassigned(p) {
		return nil
	}
	for i, f := range fn.Type().Params() {
		if f.Nname == p {
			return &ir.OwnershipRange{Param: i, Low: lo, High: hi}
		}
	}
	return nil
}

func rangeGuard(fn *ir.Func, r *ir.OwnershipRange) ir.Node {
	p := fn.Type().Param(r.Param).Nname.(*ir.Name)
	pos := p.Pos()
	low := ir.NewBinaryExpr(pos, ir.OLT, p, ir.NewInt(pos, r.Low))
	high := ir.NewBinaryExpr(pos, ir.OGT, p, ir.NewInt(pos, r.High))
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
	if !ok || x.Curfn != c.fn || x.IsClosureVar() || !x.Type().IsInteger() || ir.Reassigned(x) {
		return
	}
	c.intLimits = append(c.intLimits, intLimit{x: x, low: -1, high: math.MaxInt64, nonzero: true})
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
	x, ok := v.(*ir.Name)
	if !ok || x.Curfn != c.fn || x.IsClosureVar() || !x.Type().IsInteger() || ir.Reassigned(x) {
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

func (c *checker) provesRange(v ir.Node, r *ir.OwnershipRange) bool {
	low, high := c.integerBounds(v)
	if r.Low <= low && low <= high && high <= r.High {
		return true
	}
	// Adding a constant to a zero-based range key is common. Compare
	// against the remaining space first so neither sum can wrap.
	add, ok := v.(*ir.BinaryExpr)
	if !ok || add.Op() != ir.OADD || add.Type() != types.Types[types.TINT] || len(add.Init()) != 0 {
		return false
	}
	a, b := c.integerBounds(add.X)
	d, e := c.integerBounds(add.Y)
	return a >= 0 && a <= b && d >= 0 && d <= e && b <= r.High-e && a+d >= r.Low
}

// Narrowing can turn a nonzero integer into zero.
func (c *checker) nonzeroDivisor(v ir.Node) bool {
	if conv, ok := v.(*ir.ConvExpr); ok && (conv.Op() == ir.OCONVNOP || conv.Op() == ir.OCONV) &&
		conv.Type().IsInteger() && conv.X.Type().IsInteger() && conv.Type().Size() >= conv.X.Type().Size() {
		v = conv.X
	}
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
		if c.provesRange(arg, r) || c.provesRange(ir.StaticValue(arg), r) {
			proof := c.contractCalls[call]
			proof.target, proof.integer = fn, arg
			c.contractCalls[call] = proof
			return
		}
	}
	reject(call, "cannot prove required integer argument range")
}
