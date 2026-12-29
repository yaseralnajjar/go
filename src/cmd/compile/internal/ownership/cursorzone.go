// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"maps"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A path can depend on a boolean, the nilness of a slice, or a byte
// of an immutable string. Never cache element tests on mutable data.
type cursorTest struct {
	name   *ir.Name
	index  *ir.Name
	offset int8
	value  byte
}

type cursorZone struct {
	orderState
	tests map[cursorTest]bool
}

func (z cursorZone) test(t cursorTest, yes bool) bool {
	if old, ok := z.tests[t]; ok {
		return old == yes
	}
	z.tests[t] = yes
	return true
}

type cursorPartition struct {
	*cursorAnalysis
	vars       orderVars
	equalities []orderEquality
}

// Retain the distinction between exact and arbitrary positions only
// where the program compares the two. This separates, for example,
// the first iteration from an iteration following a separator.
type orderEquality struct {
	x, y  int
	delta int8
}

func (e orderEquality) holds(s orderState) bool {
	return s.get(e.x, e.y) == e.delta && s.get(e.y, e.x) == -e.delta
}

func (p *cursorPartition) same(a, b cursorZone) bool {
	if !maps.Equal(a.tests, b.tests) {
		return false
	}
	for _, e := range p.equalities {
		if e.holds(a.orderState) != e.holds(b.orderState) {
			return false
		}
	}
	return true
}

// A transfer can kill several tests in a parallel assignment. Never
// use the new value of one destination to describe another.
func (p *cursorPartition) transfer(z cursorZone, stmt ir.Node) cursorZone {
	next := cursorZone{p.vars.transfer(z.orderState, stmt), maps.Clone(z.tests)}
	directWrites(stmt, func(x *ir.Name) {
		if !p.names.Has(x) {
			return
		}
		// After i += k a comparison of s[i+k] is a comparison of s[i].
		// Only carry tests that now refer directly to the new position.
		var step int8
		if as, ok := stmt.(*ir.AssignOpStmt); ok {
			k := orderStep(as.AsOp, as.Y)
			if k != 0 && p.vars.shift(z.orderState, p.vars.id(x), k).id >= 0 {
				step = k
			}
		}
		for t := range next.tests {
			if t.name == x || t.index == x {
				delete(next.tests, t)
			}
		}
		if step != 0 {
			for t, yes := range z.tests {
				if t.index == x && t.offset == step {
					t.offset = 0
					next.tests[t] = yes
				}
			}
		}
		as, ok := stmt.(*ir.AssignStmt)
		if !ok {
			return
		}
		if x.Type().IsBoolean() && as.Y != nil && ir.IsConst(as.Y, constant.Bool) {
			next.tests[cursorTest{name: x}] = ir.BoolVal(as.Y)
		}
		if p.tested.Has(x) {
			switch v := as.Y.(type) {
			case nil, *ir.NilExpr:
				next.tests[cursorTest{name: x}] = true
				next.orderState = next.constrain(p.vars.id(x), 0, 0)
			case *ir.MakeExpr:
				if v.Op() == ir.OMAKESLICE {
					next.tests[cursorTest{name: x}] = false
				}
			}
		}
	})
	return next
}

// Test a byte for equality only at its original evaluation point.
// Record the answer for as long as both the header and index survive.
func (p *cursorPartition) byteTest(s orderState, l, r ir.Node) (cursorTest, bool) {
	idx, ok := l.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || idx.RType != nil || len(idx.Init()) != 0 || !idx.X.Type().IsString() || !ir.IsConst(r, constant.Int) || !ir.IsSmallIntConst(r) {
		return cursorTest{}, false
	}
	x, ok := idx.X.(*ir.Name)
	if !ok || !p.names.Has(x) || len(r.Init()) != 0 || ir.Int64Val(r) < 0 || ir.Int64Val(r) > 255 {
		return cursorTest{}, false
	}
	t := p.vars.term(s, idx.Index)
	if t.id < 0 {
		return cursorTest{}, false
	}
	var index *ir.Name
	if t.id != 0 {
		v := idx.Index
		if b, ok := v.(*ir.BinaryExpr); ok {
			v = b.X
		}
		index, ok = v.(*ir.Name)
		if !ok || p.vars.id(index) != t.id {
			return cursorTest{}, false
		}
	}
	return cursorTest{x, index, t.delta, byte(ir.Int64Val(r))}, true
}

func (p *cursorPartition) assume(z *cursorZone, cond ir.Node, yes bool) bool {
	if x, ok := cond.(*ir.Name); ok && p.names.Has(x) && x.Type().IsBoolean() {
		return z.test(cursorTest{name: x}, yes)
	}
	b, ok := cond.(*ir.BinaryExpr)
	if !ok || len(b.Init()) != 0 || b.RType != nil {
		return true
	}
	if b.Op() == ir.OEQ || b.Op() == ir.ONE {
		equal := yes == (b.Op() == ir.OEQ)
		if x, ok := nilOperand(b).(*ir.Name); ok && p.tested.Has(x) {
			if !z.test(cursorTest{name: x}, equal) {
				return false
			}
			if equal {
				z.orderState = z.constrain(p.vars.id(x), 0, 0)
			}
		}
		l, r := b.X, b.Y
		if l.Op() == ir.OLITERAL {
			l, r = r, l
		}
		if x, ok := l.(*ir.Name); ok && p.vars.id(x) >= 0 && x.Type().IsString() && len(r.Init()) == 0 && ir.IsConst(r, constant.String) && ir.StringVal(r) == "" {
			if equal {
				z.orderState = z.constrain(p.vars.id(x), 0, 0)
			} else {
				z.orderState = z.constrain(0, p.vars.id(x), -1)
			}
		}
		if t, ok := p.byteTest(z.orderState, l, r); ok {
			return z.test(t, equal)
		}
	}
	z.orderState = p.vars.branch(z.orderState, b, yes)
	// A negative upper bound on x-x has no concrete execution.
	for i := range z.n {
		if z.get(i, i) < 0 {
			return false
		}
	}
	return true
}

// Refine only unresolved accesses. For example, skipping an input
// delimiter leaves room for a later write. Joining that path with
// one that copied the entire prefix can lose the extra byte. Keep
// alternatives separate until the relevant tests agree. A proof
// must hold in every alternative, including all loop backedges.
func (a *cursorAnalysis) refineBounds(r *reachingValues, pending, proven map[ir.Node]*flowPoint) {
	vars, states := a.zones(r, nil)
	if states == nil {
		return
	}
next:
	for site, p := range pending {
		for _, z := range states[p] {
			if !vars.within(z.orderState, site) {
				continue next
			}
		}
		proven[site] = p
	}
}

// An index identifies a stable alternative at an original point.
// The progress checker needs the predecessor relation between them.
type zonePoint struct {
	at    *flowPoint
	index int
}

// Split the state when evaluating a comparison saved for later
// use. Only the truth value is attached to
// the local. Reassigning either operand kills its numeric relations
// normally, so the later branch cannot replay a stale comparison.
func (a *cursorAnalysis) savedComparison(stmt ir.Node) (*ir.Name, *ir.BinaryExpr) {
	as, ok := stmt.(*ir.AssignStmt)
	if !ok || as.Op() != ir.OAS {
		return nil, nil
	}
	x, ok := as.X.(*ir.Name)
	if !ok || !a.names.Has(x) || !x.Type().IsBoolean() {
		return nil, nil
	}
	cmp, ok := as.Y.(*ir.BinaryExpr)
	if !ok || cmp.RType != nil || len(cmp.Init()) != 0 || cmp.X.Type() != types.Types[types.TINT] || cmp.Y.Type() != types.Types[types.TINT] {
		return nil, nil
	}
	switch cmp.Op() {
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
		return x, cmp
	}
	return nil, nil
}

// Every numeric component has finite height. A predicate can only
// mention a comparison in the function or the current byte after a
// shift. Joining states with identical tests preserves those tests.
func (a *cursorAnalysis) zones(r *reachingValues, pred map[zonePoint][]zonePoint) (orderVars, map[*flowPoint][]cursorZone) {
	v := orderVars{locals: make(map[*ir.Name]int)}
	for x := range a.names {
		if x.Type() == types.Types[types.TINT] || cursorHeaderType(x.Type()) {
			v.locals[x] = v.size()
		}
	}
	if !v.fits(r) {
		return orderVars{}, nil
	}
	// Charge every alternative to the same budget as an ordinary
	// order analysis, including space for nonnumeric facts.
	budget := orderBudget
	v = v.withLengths(r)
	start := v.initial()
	part := cursorPartition{a, v, nil}
	// Bounds can depend on a specific position at a join. For
	// ranking, compare each step with its own incoming position.
	// Retain branch decisions but join different starting offsets.
	if pred == nil {
		for _, cond := range r.flow.predicate {
			if b, ok := cond.(*ir.BinaryExpr); ok {
				l, h := v.term(start, b.X), v.term(start, b.Y)
				if l.id >= 0 && h.id >= 0 && l.id != h.id {
					delta := h.delta - l.delta
					if -noOrder < delta && delta < noOrder {
						part.equalities = append(part.equalities, orderEquality{l.id, h.id, delta})
					}
				}
			}
		}
	}
	states := map[*flowPoint][]cursorZone{r.entry: {{start, make(map[cursorTest]bool)}}}
	work := []zonePoint{{r.entry, 0}}
	for len(work) > 0 {
		it := work[0]
		work = work[1:]
		p := it.at
		out := part.transfer(states[p][it.index], r.flow.stmt[p])
		edges := r.flow.next[p]
		cond := r.flow.predicate[p]
		var saved *ir.Name
		if len(edges) == 1 {
			if x, cmp := a.savedComparison(r.flow.stmt[p]); x != nil && a.live[p].Has(x) {
				// Both values flow to the same continuation. Keep them
				// separate only while the saved result is live.
				edges = []*flowPoint{edges[0], edges[0]}
				saved, cond = x, cmp
			}
		}
		for i, next := range edges {
			z := out
			if len(edges) == 2 {
				z.tests = maps.Clone(z.tests)
				if saved != nil {
					z.tests[cursorTest{name: saved}] = i == 0
				}
				if !part.assume(&z, cond, i == 0) {
					continue
				}
			}
			for t := range z.tests {
				if !a.live[p].Has(t.name) || t.index != nil && !a.live[p].Has(t.index) {
					delete(z.tests, t)
				}
			}
			j := slices.IndexFunc(states[next], func(old cursorZone) bool { return part.same(old, z) })
			if j < 0 {
				budget -= len(z.dist) + 64 + 32*len(z.tests)
				if budget < 0 {
					return orderVars{}, nil
				}
				j = len(states[next])
				z.dist = slices.Clone(z.dist)
				states[next] = append(states[next], z)
				work = append(work, zonePoint{next, j})
			} else if states[next][j].join(z.orderState) {
				work = append(work, zonePoint{next, j})
			}
			if pred != nil {
				// A non-changing join is still an edge. Dropping it could
				// hide a zero-progress cycle from the ranking check.
				to := zonePoint{next, j}
				if !slices.Contains(pred[to], it) {
					pred[to] = append(pred[to], it)
				}
			}
		}
	}
	return v, states
}
