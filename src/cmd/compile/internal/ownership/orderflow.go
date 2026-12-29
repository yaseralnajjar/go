// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"math"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Track differences between signed int locals and lengths of local headers.
// Column zero is the constant zero. The entry (i,j) bounds i-j from above
// in mathematical integers. Thus i < j is -1 and i <= j is 0. A join
// takes the weaker bound independently for each pair. This preserves e.g.
// 0 <= lo <= hi <= len(s) even when all three values change in a loop.
type orderState struct {
	n    int
	dist []int8
}

// Keep the domain finite even for loops with no recognizable trip count.
// Weakening a very negative bound is sound. A large positive bound must
// become unknown, never a smaller positive bound.
const noOrder int8 = 5

func (s orderState) get(i, j int) int8    { return s.dist[i*s.n+j] }
func (s orderState) put(i, j int, d int8) { s.dist[i*s.n+j] = max(-noOrder+1, min(noOrder, d)) }

func (s orderState) join(other orderState) bool {
	changed := false
	for i, d := range other.dist {
		if d > s.dist[i] {
			s.dist[i] = d
			changed = true
		}
	}
	return changed
}

// Extend every known path through one new edge. The input may be shared
// with another successor. No proof depends on recognizing an infeasible edge.
func (s orderState) constrain(x, y int, d int8) orderState {
	if s.get(x, y) <= d {
		return s
	}
	out := orderState{s.n, slices.Clone(s.dist)}
	for i := range s.n {
		a := s.get(i, x)
		if a == noOrder {
			continue
		}
		for j := range s.n {
			if b := s.get(y, j); b != noOrder {
				out.put(i, j, min(s.get(i, j), a+d+b))
			}
		}
	}
	return out
}

type orderTerm struct {
	id    int // -1 if unknown
	delta int8
}

func (s orderState) difference(a, b orderTerm) int8 {
	if a.id >= 0 && b.id >= 0 {
		if d := s.get(a.id, b.id); d != noOrder {
			return min(noOrder, d+a.delta-b.delta)
		}
	}
	return noOrder
}

// An increment needs a strictly larger machine int as a witness.
// Symmetrically a decrement needs a smaller one, or a nonnegative operand.
func (v orderVars) shift(s orderState, x int, delta int8) orderTerm {
	if x >= 0 {
		if delta < 0 && s.get(0, x) <= 0 {
			return orderTerm{x, delta}
		}
		for y := range s.n {
			if delta > 0 && s.get(x, y) <= -delta || delta < 0 && s.get(y, x) <= delta {
				return orderTerm{x, delta}
			}
		}
		// Inclusive bounds do not require a larger local when the
		// limit is constant. Test the remaining room by subtraction,
		// even for a length within one step of MaxInt.
		if delta > 0 {
			for limit, j := range v.lengths {
				if d := s.get(x, j); d != noOrder && int64(d+delta) <= math.MaxInt64-limit {
					return orderTerm{x, delta}
				}
			}
		}
	}
	return orderTerm{-1, 0}
}

// Keep steps in the same finite domain as the distance witnesses.
func orderStep(op ir.Op, n ir.Node) int8 {
	if n == nil || len(n.Init()) != 0 || !n.Type().IsInteger() || !ir.IsSmallIntConst(n) {
		return 0
	}
	k := ir.Int64Val(n)
	if k <= -int64(noOrder) || k >= int64(noOrder) {
		return 0
	}
	switch op {
	case ir.OADD:
		return int8(k)
	case ir.OSUB:
		return -int8(k)
	}
	return 0
}

type orderVars struct {
	locals  map[*ir.Name]int
	lengths map[int64]int
}

func (v orderVars) size() int { return 1 + len(v.locals) + len(v.lengths) }

// Keep a column for each constant allocation length. The finite
// difference domain cannot otherwise represent both n <= len(buf)
// and len(buf) <= n when n is large. The same column lets shift
// prove that an inclusive upper bound leaves room for a step.
// If the extra columns would exceed the analysis budget, keep the
// original local-variable proof.
func (v orderVars) withLengths(r *reachingValues) orderVars {
	for _, stmt := range r.flow.stmt {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || v.id(as.X) < 0 {
			continue
		}
		m, ok := as.Y.(*ir.MakeExpr)
		if !ok || m.Op() != ir.OMAKESLICE || m.Len.Type().Kind() != types.TINT || !ir.IsConst(m.Len, constant.Int) {
			continue
		}
		k := ir.Int64Val(m.Len)
		if k <= 0 {
			continue
		}
		if v.lengths == nil {
			v.lengths = make(map[int64]int)
		}
		if _, ok := v.lengths[k]; !ok {
			v.lengths[k] = v.size()
		}
		if !v.fits(r) {
			v.lengths = nil
			break
		}
	}
	return v
}

func (v orderVars) id(n ir.Node) int {
	if x, ok := n.(*ir.Name); ok {
		if i, ok := v.locals[x]; ok {
			return i
		}
	}
	return -1
}

func (v orderVars) term(s orderState, n ir.Node) orderTerm {
	if n != nil && n.Type() != nil && n.Type().Kind() == types.TINT && len(n.Init()) == 0 {
		switch n := n.(type) {
		case *ir.Name:
			return orderTerm{v.id(n), 0}
		case *ir.BasicLit:
			// Keep literals exact until the direction of the inequality
			// is known. Two such offsets plus two path lengths fit int8.
			k := ir.Int64Val(n)
			if id, ok := v.lengths[k]; ok {
				return orderTerm{id, 0}
			}
			if -32 <= k && k <= 32 {
				return orderTerm{0, int8(k)}
			}
		case *ir.UnaryExpr:
			if n.Op() == ir.OLEN {
				return orderTerm{v.id(n.X), 0}
			}
		case *ir.BinaryExpr:
			if k := orderStep(n.Op(), n.Y); k != 0 && n.RType == nil {
				return v.shift(s, v.id(n.X), k)
			}
		}
	}
	return orderTerm{-1, 0}
}

func (v orderVars) branch(s orderState, cmp *ir.BinaryExpr, yes bool) orderState {
	a, b := v.term(s, cmp.X), v.term(s, cmp.Y)
	if a.id < 0 || b.id < 0 {
		return s
	}
	le := func(x, y orderTerm, strict bool) {
		d := y.delta - x.delta
		if strict {
			d--
		}
		s = s.constrain(x.id, y.id, d)
	}
	op := cmp.Op()
	if op == ir.OGT || op == ir.OGE {
		a, b = b, a
		op = commuteComparison(op)
	}
	switch op {
	case ir.OLT, ir.OLE:
		if yes {
			le(a, b, op == ir.OLT)
		} else {
			le(b, a, op == ir.OLE)
		}
	case ir.OEQ, ir.ONE:
		if yes == (op == ir.OEQ) {
			le(a, b, false)
			le(b, a, false)
		} else if s.difference(a, b) <= 0 {
			// a <= b and a != b imply a < b. A nonzero length is
			// positive, but an unordered pair of ints can go either way.
			le(a, b, true)
		} else if s.difference(b, a) <= 0 {
			le(b, a, true)
		}
	}
	return s
}

// A new value may be bounded by two different old values. For
// example, a positive extent divided into parts gives a cut strictly
// below the old extent. These facts survive overwriting that extent.
type orderRange struct{ lo, hi orderTerm }

func (v orderVars) assigned(s orderState, n ir.Node) orderRange {
	if b, ok := n.(*ir.BinaryExpr); ok && b.Op() == ir.ODIV && b.Type().Kind() == types.TINT && len(b.Init()) == 0 && bound(b.Y, -1) > 1 {
		x := v.term(s, b.X)
		if d := s.difference(orderTerm{}, x); d <= 0 {
			if d < 0 {
				x.delta--
			}
			return orderRange{orderTerm{}, x}
		}
	}
	t := v.term(s, n)
	return orderRange{t, t}
}

// Every right hand side reads the incoming state, even when another
// destination overwrites its source. Unknown writes forget both directions.
func (v orderVars) updates(s orderState, stmt ir.Node) []orderRange {
	var terms []orderRange
	directWrites(stmt, func(x *ir.Name) {
		i, ok := v.locals[x]
		if !ok {
			return
		}
		if terms == nil {
			terms = make([]orderRange, s.n)
			for j := range terms {
				terms[j] = orderRange{orderTerm{j, 0}, orderTerm{j, 0}}
			}
		}
		rhs := assignmentValue(stmt, x)
		if x.Type().Kind() != types.TINT {
			t := orderTerm{v.id(rhs), 0}
			// make evaluates its length before its capacity. Only
			// preserve a length that still names the same value.
			if m, ok := rhs.(*ir.MakeExpr); ok && m.Op() == ir.OMAKESLICE && len(m.Init()) == 0 && (m.Cap == nil || stableOffset(m.Cap)) {
				t = v.term(s, m.Len)
			}
			terms[i] = orderRange{t, t}
			return
		}
		terms[i] = v.assigned(s, rhs)
		if a, ok := stmt.(*ir.AssignOpStmt); ok {
			if k := orderStep(a.AsOp, a.Y); k != 0 {
				t := v.shift(s, i, k)
				terms[i] = orderRange{t, t}
			}
		}
	})
	return terms
}

func (v orderVars) transfer(s orderState, stmt ir.Node) orderState {
	terms := v.updates(s, stmt)
	if terms == nil {
		return s
	}
	out := orderState{s.n, make([]int8, len(s.dist))}
	for i, a := range terms {
		for j, b := range terms {
			if i != j {
				out.put(i, j, s.difference(a.hi, b.lo))
			}
		}
	}
	for x, i := range v.locals {
		if x.Type().Kind() != types.TINT {
			out.put(0, i, min(out.get(0, i), 0))
		}
	}
	return out
}

// A successful range step assigns a nonnegative key strictly below
// the count or length saved on entry. Relate it to the current local
// only if every backedge preserves that local. A write to the key in
// the body still kills the relation in transfer. The exit edge bypasses
// the step, including when the count is zero or negative.
type rangeOrder struct{ key, limit int }

func (v orderVars) rangeOrders(f *forwardFlow) map[*flowPoint]rangeOrder {
	var steps map[*flowPoint]rangeOrder
	for p, stmt := range f.stmt {
		r, ok := stmt.(*ir.RangeStmt)
		if !ok || r.Key == nil || len(r.Key.Init()) != 0 || len(r.X.Init()) != 0 || r.Value != nil {
			continue
		}
		limit := r.X
		if n, ok := limit.(*ir.UnaryExpr); ok && n.Op() == ir.OLEN {
			limit = n.X
		}
		x, ok := limit.(*ir.Name)
		if !ok || len(x.Init()) != 0 || r.Key == x || v.id(x) < 0 || v.id(r.Key) < 0 ||
			!r.Key.Type().IsKind(types.TINT) || !x.Type().IsKind(types.TINT) && !x.Type().IsSlice() && !x.Type().IsString() ||
			writesIndices(r.Body, x, nil) {
			continue
		}
		if steps == nil {
			steps = make(map[*flowPoint]rangeOrder)
		}
		steps[p] = rangeOrder{v.id(r.Key), v.id(x)}
	}
	return steps
}

func orderDistance(d int64) int8 {
	return int8(max(1-int64(noOrder), min(int64(noOrder), d)))
}

func (v orderVars) initial() orderState {
	n := v.size()
	initial := orderState{n, make([]int8, n*n)}
	for i := range initial.dist {
		if i%(n+1) != 0 {
			initial.dist[i] = noOrder
		}
	}
	for x, i := range v.locals {
		if x.Type().Kind() != types.TINT {
			initial.put(0, i, 0)
		}
	}
	// All constants here are nonnegative, so these differences
	// fit in int64. Clamp only after taking the exact difference.
	for x, i := range v.lengths {
		initial.put(i, 0, orderDistance(x))
		initial.put(0, i, orderDistance(-x))
		for y, j := range v.lengths {
			initial.put(i, j, orderDistance(x-y))
		}
	}
	return initial
}

func (v orderVars) solve(r *reachingValues) map[*flowPoint]orderState {
	n := v.size()
	initial := v.initial()
	steps := v.rangeOrders(r.flow)
	return solveForward(r, initial, func(p *flowPoint, in orderState) orderState {
		out := v.transfer(in, r.flow.stmt[p])
		if step, ok := steps[p]; ok {
			out = out.constrain(0, step.key, 0).constrain(step.key, step.limit, -1)
		}
		return out
	}, v.branch, func(s orderState) orderState {
		return orderState{n, slices.Clone(s.dist)}
	}, func(old, next orderState, loop bool) bool {
		return old.join(next)
	})
}

// A call may borrow several views at once. Keep the order at the call
// separate from the proof that each view was valid when it was created.
type callOrders map[ir.Node]callOrder
type callOrder struct {
	vars  orderVars
	state orderState
}

func (o callOrder) before(a, b *ir.Name) bool {
	i, j := o.vars.id(a), o.vars.id(b)
	return i >= 0 && j >= 0 && o.state.get(i, j) <= 0
}

func orderedLocals(r *reachingValues) orderVars {
	fn := r.fn
	v := orderVars{locals: make(map[*ir.Name]int)}
	for _, x := range fn.Dcl {
		if x.Curfn != fn || x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.IsClosureVar() || x.AutoTemp() || x.Addrtaken() || r.blocked[x] {
			continue
		}
		if _, ok := v.locals[x]; ok {
			continue
		}
		if t := x.Type(); t.Kind() == types.TINT || t.IsSlice() || t.IsString() {
			v.locals[x] = v.size()
		}
	}
	if !v.fits(r) {
		return orderVars{}
	}
	return v.withLengths(r)
}

// Bound quadratic storage on generated code. An omitted proof
// leaves the ordinary check in place.
const orderBudget = 1 << 20

func (v orderVars) fits(r *reachingValues) bool {
	n := v.size()
	return len(v.locals) > 0 && n <= 33 && len(r.flow.next) <= orderBudget/(n*n)
}

// Bounds apply to the current header, never to an owner or another view
// of the same backing store. Exclude names that can change indirectly.
func proveOrder(fn *ir.Func, points map[*ir.IndexExpr]*flowPoint, windows map[*ir.SliceExpr]*flowPoint, calls map[ir.Node]*flowPoint, lengths lengthWindows) callOrders {
	f := valueFlow{points: points, endpoints: windows}
	r := f.graph(fn, calls)
	if r == nil {
		return nil
	}
	v := orderedLocals(r)
	if len(v.locals) == 0 {
		return nil
	}
	in := v.solve(r)
	for at, p := range points {
		if s, ok := in[p]; ok && v.within(s, at) {
			at.SetBounded(true)
		}
	}
	for at, p := range windows {
		if s, ok := in[p]; ok && v.within(s, at) {
			if lengths != nil && at.X.Type().IsSlice() {
				lengths[at] = at.X.(*ir.Name)
			}
			at.SetBounded(true)
		}
	}
	if len(calls) == 0 {
		return nil
	}
	orders := make(callOrders)
	for call, p := range calls {
		if s, ok := in[p]; ok {
			orders[call] = callOrder{v, s}
		}
	}
	return orders
}

// Check against visible length, never spare capacity. The same
// predicate applies to a join or to each of its alternatives.
func (v orderVars) within(s orderState, site ir.Node) bool {
	switch at := site.(type) {
	case *ir.IndexExpr:
		i := v.term(s, at.Index)
		return s.difference(orderTerm{}, i) <= 0 && s.difference(i, orderTerm{v.id(at.X), 0}) < 0
	case *ir.SliceExpr:
		prev := orderTerm{}
		for _, n := range []ir.Node{at.Low, at.High, at.Max} {
			if n != nil {
				t := v.term(s, n)
				if s.difference(prev, t) > 0 {
					return false
				}
				prev = t
			}
		}
		return s.difference(prev, orderTerm{v.id(at.X), 0}) <= 0
	}
	return false
}
