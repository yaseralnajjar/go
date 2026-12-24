// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// An ordinary scalar tuple has the same component positions before
// and after lowering. Other result conventions carry separate effects.
func lengthSignature(sig *types.Type, b *ir.OwnershipLength) bool {
	if b == nil || b.Param < 0 || b.Param >= sig.NumParams() || b.Result < 0 || b.Result >= sig.NumResults() ||
		sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() ||
		sig.Result(b.Result).Type != types.Types[types.TINT] || !scalarResults(sig) {
		return false
	}
	t := sig.Param(b.Param).Type
	if b.MatchByte != 0 {
		i := b.MatchByte - 1
		return b.Strict && t.IsString() && i >= 0 && i < sig.NumParams() && types.Identical(sig.Param(i).Type, types.ByteType)
	}
	return t.IsString() || view(t)
}

// Converting bytes to a string or back preserves byte offsets even
// for malformed UTF-8. A rune conversion changes the unit of measure.
func lengthArgument(call *ir.CallExpr, pkg *ir.Package, result int) (ir.Node, *ir.OwnershipLength) {
	fn := directTarget(call)
	if fn == nil || call.GoDefer || call.IsDDD || len(call.Init()) != 0 || len(call.Args) != fn.Type().NumParams() {
		return nil, nil
	}
	b := pkg.OwnershipSummaries[fn].Length
	if !lengthSignature(fn.Type(), b) || b.Result != result {
		return nil, nil
	}
	arg := call.Args[b.Param]
	if conv, ok := arg.(*ir.ConvExpr); ok && len(conv.Init()) == 0 && (conv.Op() == ir.OBYTES2STR || conv.Op() == ir.OSTR2BYTES) {
		arg = conv.X
	}
	return arg, b
}

// Follow a tuple only through the original noder temporaries. In
// particular, a different int from the same call is not interchangeable.
func lengthTuple(fn *ir.Func, values ir.Nodes) *ir.CallExpr {
	if len(values) < 2 {
		return nil
	}
	inner := resultCallInit(values[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
		return nil
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || directTarget(call) == nil || !verifiedResultTemps(fn, call.Fun.Type(), inner, values) {
		return nil
	}
	return call
}

// All right-hand sides precede the stores. If x occurs twice, only
// its last destination determines the outgoing value.
func assignedCallResult(stmt ir.Node, x *ir.Name) (*ir.CallExpr, int) {
	switch as := stmt.(type) {
	case *ir.AssignStmt:
		if call, ok := as.Y.(*ir.CallExpr); ok && as.Op() == ir.OAS && as.X == x {
			return call, 0
		}
	case *ir.AssignListStmt:
		if as.Op() == ir.OAS2 && len(as.Lhs) == len(as.Rhs) {
			if call := lengthTuple(x.Curfn, as.Rhs); call != nil {
				for i := len(as.Lhs) - 1; i >= 0; i-- {
					if as.Lhs[i] == x {
						return call, i
					}
				}
			}
		}
	}
	return nil, -1
}

func lengthAssignment(stmt ir.Node, x *ir.Name, pkg *ir.Package) (ir.Node, *ir.OwnershipLength) {
	if call, i := assignedCallResult(stmt, x); call != nil {
		return lengthArgument(call, pkg, i)
	}
	return nil, nil
}

// The first statement can save the original length before a search
// consumes its input. Never use a snapshot of an already shortened
// or replaced header as evidence about the caller's input.
func initialLength(fn *ir.Func) (snapshot, input *ir.Name) {
	as, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || as.Op() != ir.OAS || !as.Def || len(as.Init()) != 1 {
		return nil, nil
	}
	x, ok := as.X.(*ir.Name)
	d, declared := as.Init()[0].(*ir.Decl)
	size, measured := as.Y.(*ir.UnaryExpr)
	if !ok || !declared || d.Op() != ir.ODCL || d.X != x || x.Defn != as ||
		!measured || size.Op() != ir.OLEN || len(size.Init()) != 0 || !stableCountLocal(fn, x) {
		return nil, nil
	}
	p, _ := size.X.(*ir.Name)
	return x, p
}

// A proof is relative to a single incoming parameter. A range key is
// bounded by the header evaluated at loop entry. If that header can
// change, only the original length snapshot remains valid.
type lengthLimitProof struct {
	pkg             *ir.Package
	input, snapshot *ir.Name
	stable          bool
	minimum         map[*flowPoint]int64
	nonempty        map[*flowPoint]bool
}

// A suffix can only shrink the parameter on a normal return. Keep a
// lower bound on its current length, which also bounds the original
// length from below. Forget the entire minimum at each write. Whether
// the cut itself is in bounds is checked separately at its use.
func (r *reachingValues) suffixLengths(p *ir.Name) map[*flowPoint]int64 {
	if r.blocked[p] {
		return nil
	}
	cuts := make(map[*flowPoint]int64)
	for point, stmt := range r.flow.stmt {
		if !writesIndex(stmt, p, nil) {
			continue
		}
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Def || len(as.Init()) != 0 {
			return nil
		}
		v, ok := as.Y.(*ir.SliceExpr)
		if !ok || !suffixWindow(v, p) {
			return nil
		}
		cuts[point] = variableAdvance
	}
	return (sliceLengths{advances: cuts}).minimum(r.flow, r.entry, p)
}

// The original index still needs its own bounds proof. On the normal
// edge after the load, a stable input contains at least index+1 elements.
// The range step is present only on the edge entering the loop body.
func (r *reachingValues) inputLengths(p *ir.Name) map[*flowPoint]int64 {
	after := make(map[*flowPoint]int64)
	record := func(point *flowPoint, v ir.Node) {
		if idx, ok := v.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX && idx.X == p {
			if i := bound(idx.Index, -1); i >= 0 && i < maxOwnedBytes {
				after[point] = max(after[point], i+1)
			}
		}
	}
	for point, stmt := range r.flow.stmt {
		switch n := stmt.(type) {
		case *ir.RangeStmt:
			if n.X == p || currentLength(n.X, p) {
				after[point] = 1
			}
		case *ir.AssignStmt:
			record(point, n.Y)
		}
	}
	// Only the controlling operand is known to run. In particular the
	// right operand of a short circuit has its own evaluation point.
	for point, cond := range r.flow.predicate {
		if test, ok := cond.(*ir.BinaryExpr); ok {
			record(point, test.X)
			record(point, test.Y)
		}
	}
	return (sliceLengths{after: after}).minimum(r.flow, r.entry, p)
}

func (g valueGoal) accepts(input ir.Node, b *ir.OwnershipLength) bool {
	return b != nil && g.limit.stable && input == g.limit.input && g.satisfiedBy(*b)
}

func (g valueGoal) satisfiedBy(b ir.OwnershipLength) bool {
	lower := !g.nonnegative || b.Nonnegative || g.onePast && g.strict && b.OnePast
	return lower && (!g.strict || b.Strict) && (!g.progress || b.Progress)
}

func (g *valueGoal) lengthSource(n ir.Node, x *ir.Name, at *flowPoint) (*ir.Name, bool) {
	b := g.limit
	if r, ok := n.(*ir.RangeStmt); ok {
		return nil, !g.progress && b.stable && r.Key == x && r.Value != x && (r.X == b.input || currentLength(r.X, b.input))
	}
	if as, ok := n.(*ir.AssignStmt); ok && as.Y == nil && as.Op() == ir.OAS {
		return nil, (!g.strict || b.minimum[at] > 0) && (!g.progress || !b.nonempty[at])
	}
	if input, fact := lengthAssignment(n, x, b.pkg); fact != nil {
		return nil, g.accepts(input, fact)
	}
	return g.lengthOperand(assignmentValue(n, x), at)
}

// A lower bound and a strict upper bound are independent. In
// particular, a failed search may return -1 even for empty input.
func (g *valueGoal) lengthOperand(v ir.Node, at *flowPoint) (*ir.Name, bool) {
	b := g.limit
	if v == nil || len(v.Init()) != 0 || v.Type() != types.Types[types.TINT] {
		return nil, false
	}
	if copyBound(v, b.input) != nil {
		return nil, b.stable && !g.strict && !g.progress
	}
	minLen := b.minimum[at]
	if ir.IsConst(v, constant.Int) {
		n := ir.Int64Val(v)
		return nil, (!g.progress || n > 0 || !b.nonempty[at]) && (!g.nonnegative || n >= 0 || g.onePast && n == -1) && (n < minLen || !g.strict && n == minLen)
	}
	if call, ok := v.(*ir.CallExpr); ok {
		return nil, g.accepts(lengthArgument(call, b.pkg, 0))
	}
	if x, ok := v.(*ir.Name); ok && x != b.snapshot {
		return x, x.Class == ir.PAUTO || x.Class == ir.PPARAMOUT
	}
	// Subtraction cannot overflow. Both operands lie in [0, MaxInt].
	if sub, ok := v.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && len(sub.Y.Init()) == 0 {
		// A reverse index len(s)-1-i is in [0,len(s)) exactly when
		// i is. Prove that stronger fact at the point of subtraction.
		// In particular a -1 sentinel for i would produce len(s).
		if b.stable && endOffset(sub.X, b.input) == 1 && !g.progress {
			i, ok := sub.Y.(*ir.Name)
			if !ok || i.Class != ir.PAUTO || i.Type() != types.Types[types.TINT] {
				return nil, false
			}
			*g = valueGoal{limit: b, strict: true, nonnegative: true}
			return i, true
		}
		if k := bound(sub.Y, -1); k >= 0 {
			// Compare the difference instead of adding one to a
			// potentially maximal minimum length.
			if g.nonnegative && k > minLen && (!g.onePast || k-minLen > 1) {
				return nil, false
			}
			if g.strict && k == 0 || g.progress && k > 0 && k >= minLen {
				return nil, false
			}
		} else if sub.X == b.snapshot && currentLength(sub.Y, b.input) && b.minimum != nil {
			// The consumed count cannot exceed the initial length.
			// It is a valid index only while a suffix remains.
			return nil, !g.progress && (!g.strict || minLen > 0)
		} else if sub.Y.Op() != ir.OLEN || g.strict || g.nonnegative {
			return nil, false
		}
		v = sub.X
	} else if g.strict {
		return nil, false
	}
	return nil, v == b.snapshot || b.stable && currentLength(v, b.input)
}

func (r *reachingValues) provesResult(returns []*ir.ReturnStmt, result int, goal valueGoal) bool {
	var pending []*valueProof
	for _, ret := range returns {
		at := r.flow.events[ret]
		if at == nil {
			return false
		}
		if goal.allocation != nil {
			if len(ret.Results) == 0 {
				return false
			}
			x, ok := ret.Results[result].(*ir.Name)
			if !ok {
				return false
			}
			pending = append(pending, r.require(r.need(at, x, goal)))
			continue
		}
		var v ir.Node
		if len(ret.Results) == 0 {
			x, _ := r.fn.Type().Result(result).Nname.(*ir.Name)
			if x == nil || x.Class != ir.PPARAMOUT {
				return false
			}
			v = x
		} else if call := lengthTuple(r.fn, ret.Results); call != nil {
			if !goal.accepts(lengthArgument(call, goal.limit.pkg, result)) {
				return false
			}
			continue
		} else {
			v = ret.Results[result]
		}
		operand := goal
		x, ok := operand.lengthOperand(v, at)
		if !ok {
			return false
		}
		if x != nil {
			pending = append(pending, r.require(r.need(at, x, operand)))
		}
	}
	r.solve()
	return allProven(pending)
}

// Build one graph for all result components and parameter candidates.
// Only publish a relation that holds at every exit, including bare
// returns and the path that executes a loop zero times.
func lengthReturns(fn *ir.Func) ([]*ir.ReturnStmt, *reachingValues) {
	var returns []*ir.ReturnStmt
	events := make(map[ir.Node]*flowPoint)
	if ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return n.Op() == ir.ODEFER || n.Op() == ir.OGO || n.Op() == ir.OCLOSURE || n.Op() == ir.OGOTO
		}
		if len(ret.Results) != 0 && len(ret.Results) != fn.Type().NumResults() || len(ret.Init()) != 0 {
			return true
		}
		returns = append(returns, ret)
		events[ret] = nil
		return false
	}) || len(returns) == 0 {
		return nil, nil
	}
	return returns, new(valueFlow).graph(fn, events)
}

func inferLengthResult(pkg *ir.Package, fn *ir.Func) {
	sig := fn.Type()
	if !concreteBody(fn) || fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) || sig.NumParams() == 0 || !scalarResults(sig) {
		return
	}
	var results []int
	for j, f := range sig.Results() {
		if f.Type == types.Types[types.TINT] {
			results = append(results, j)
		}
	}
	if len(results) == 0 {
		return
	}
	var returns []*ir.ReturnStmt
	var graph *reachingValues
	oracle := indexOracle(fn)
	for i, field := range sig.Params() {
		p, _ := field.Nname.(*ir.Name)
		if p == nil || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() || !(field.Type.IsString() || view(field.Type)) {
			continue
		}
		if graph == nil {
			returns, graph = lengthReturns(fn)
			if graph == nil {
				return
			}
		}
		proof := &lengthLimitProof{pkg: pkg, input: p, stable: !oracle().Reassigned(p)}
		if snapshot, initial := initialLength(fn); initial == p {
			proof.snapshot = snapshot
		}
		if proof.stable {
			proof.minimum = graph.inputLengths(p)
		} else if proof.snapshot == nil {
			continue
		} else {
			proof.minimum = graph.suffixLengths(p)
		}
		for _, j := range results {
			if !graph.provesResult(returns, j, valueGoal{limit: proof}) {
				continue
			}
			fact := pkg.OwnershipSummaries[fn]
			fact.Length = &ir.OwnershipLength{
				Param: i, Result: j,
				Strict:      graph.provesResult(returns, j, valueGoal{limit: proof, strict: true}),
				Nonnegative: graph.provesResult(returns, j, valueGoal{limit: proof, nonnegative: true}),
			}
			if fact.Length.Strict && sig.NumResults() == 1 && p.Type().IsString() {
				fact.Length.MatchByte = proof.matchByte(fn, returns)
			}
			if fact.Length.Nonnegative {
				proof.nonempty = graph.nonemptyPaths(proof)
				fact.Length.Progress = graph.provesResult(returns, j, valueGoal{limit: proof, nonnegative: true, progress: true})
			} else if fact.Length.Strict {
				fact.Length.OnePast = graph.provesResult(returns, j, valueGoal{limit: proof, strict: true, nonnegative: true, onePast: true})
			}
			saveSummary(pkg, fn, fact)
			return
		}
	}
}
