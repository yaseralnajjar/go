// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Independently walk back from uses in the lowered body. Every path
// must encounter a binding before the declaration. Check each possible
// owner separately, so a write on an unrelated arm is harmless.
func verifyJoinedLoans(fn *ir.Func, plans map[*ir.Name]*joinedLoan, reads callReads) bool {
	g, entry := joinedGraph(fn, plans, reads)
	if !g.valid {
		return false
	}
	bindings := make(map[*ir.AssignStmt]bool)
	for _, stmt := range g.forward.stmt {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok {
			continue
		}
		x, _ := as.X.(*ir.Name)
		if plan := plans[x]; plan != nil {
			if bindings[as] || as != plan.decl && plan.sources[as].root == nil {
				return false
			}
			bindings[as] = true
		}
	}
	for x, plan := range plans {
		if !bindings[plan.decl] || view(x.Type()) && plan.packet == nil && !plan.stableAfterUse(g.forward, x) {
			return false
		}
		places := make(map[loan]bool)
		for as, place := range plan.sources {
			if !bindings[as] || as.X != x || as.Y == nil {
				return false
			}
			if v := plan.packet; v != nil {
				s, ok := as.Y.(*ir.SliceExpr)
				if as != plan.decl || !ok || !v.borrowed() || !v.valid(s) || v.loan() != place {
					return false
				}
			} else if joinedSource(as.Y) != place {
				return false
			}
			places[place] = true
		}
		for place := range places {
			if !plan.verify(g, entry, x, place) {
				return false
			}
		}
	}
	return true
}

func (plan *joinedLoan) verify(g *flowGraph, entry *flowPoint, x *ir.Name, origin loan) bool {
	type demand struct {
		point               *flowPoint
		exclusive, conflict bool
	}
	var work []demand
	for _, p := range g.uses[x] {
		as, _ := g.forward.stmt[p].(*ir.AssignStmt)
		if plan.sources[as].root == nil && as != plan.decl {
			work = append(work, demand{point: p})
		}
	}
	seen := make(map[demand]bool)
	for len(work) > 0 {
		d := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[d] {
			continue
		}
		seen[d] = true
		p := d.point
		as, _ := g.forward.stmt[p].(*ir.AssignStmt)
		if src := plan.sources[as]; src.root != nil {
			if src == origin && d.conflict {
				return false
			}
			continue
		}
		if p == entry || as == plan.decl || len(p.pred) == 0 {
			return false
		}
		for _, use := range p.uses {
			if use.root == x && !use.read {
				d.exclusive = true
			}
		}
		for _, use := range p.uses {
			if use.root == origin.root && use.intersects(origin) && (!use.read || d.exclusive) {
				d.conflict = true
			}
		}
		for _, prev := range p.pred {
			work = append(work, demand{prev, d.exclusive, d.conflict})
		}
	}
	return true
}

// A length fact for one header must never reach a use of a
// different header under the same name. Walk back from all bindings
// to exclude any earlier bounds fact, including one across a backedge.
// A declaration starts with no length facts from a prior iteration.
func (plan *joinedLoan) stableAfterUse(f *forwardFlow, x *ir.Name) bool {
	var work []*flowPoint
	for p, n := range f.stmt {
		if as, ok := n.(*ir.AssignStmt); ok && as != plan.decl && plan.sources[as].root != nil {
			work = append(work, p.pred...)
		}
	}
	seen := make(map[*flowPoint]bool)
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		as, _ := f.stmt[p].(*ir.AssignStmt)
		if as == plan.decl {
			continue
		}
		if plan.sources[as].root == nil {
			for _, use := range p.uses {
				if use.root == x && !use.transient {
					return false
				}
			}
		}
		work = append(work, p.pred...)
	}
	return true
}
