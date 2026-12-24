// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
)

// Independently walk back from uses in the lowered body. Every path
// must encounter a binding before the declaration. Check each possible
// owner separately, so a write on an unrelated arm is harmless.
func verifyJoinedLoans(fn *ir.Func, plans map[*ir.Name]*joinedLoan, reads callReads) bool {
	g, entry := joinedGraph(fn, plans, reads)
	if !g.valid {
		return false
	}
	bindings := make(map[*ir.AssignStmt]bool)
	var children map[*ir.Name][]*ir.Name
	for _, stmt := range g.forward.stmt {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok {
			continue
		}
		x, _ := as.X.(*ir.Name)
		plan := plans[x]
		src := copySource(as.Y)
		if plan == nil {
			if plans[src] != nil {
				return false
			} // untracked copy
			continue
		}
		if plan.cursorStep(as, x) {
			if _, ok := cursorUpdate(as, x); !ok || !as.Y.(*ir.SliceExpr).Bounded() {
				return false
			}
			continue
		}
		if bindings[as] || as != plan.decl && plan.sources[as].root == nil {
			return false
		}
		bindings[as] = true
		// Recover copy edges from the lowered assignments. Do not
		// trust the numbering or the order used during inference.
		if plans[src] == nil {
			if plan.parent != nil {
				return false
			}
			continue
		}
		if src != plan.parent || as != plan.decl || !as.Def || x.Defn != as || plans[src].packet != nil ||
			len(plan.sources) != 1 || plan.sources[as] != whole(src) || !maps.Equal(plan.roots, plans[src].roots) {
			return false
		}
		if children == nil {
			children = make(map[*ir.Name][]*ir.Name)
		}
		children[src] = append(children[src], x)
	}
	writes := indexOracle(fn)
	var descendants ir.NameSet
	var work []*ir.Name
	for x, plan := range plans {
		if plan.fixedHeaders && !plan.stableSources(writes()) {
			return false
		}
		clear(descendants)
		work = append(work, children[x]...)
		for len(work) > 0 {
			child := work[len(work)-1]
			work = work[:len(work)-1]
			if child == x || descendants.Has(child) {
				return false
			}
			descendants.Add(child)
			work = append(work, children[child]...)
		}
		if !bindings[plan.decl] || plan.empty && !plan.zeroHeader(x) {
			return false
		}
		places := make(map[loan]bool)
		for as, place := range plan.sources {
			if !bindings[as] || as.X != x || as.Y == nil {
				return false
			}
			if plan.parent != nil {
				if !plan.validWindow(as.Y) {
					return false
				}
			} else if v := plan.packet; v != nil {
				s, ok := as.Y.(*ir.SliceExpr)
				if as != plan.decl || !ok || !v.borrowed() || !v.valid(s) || v.loan() != place {
					return false
				}
			} else if !plan.validSource(as, place) {
				return false
			}
			if plan.parent == nil && !plan.roots[place.root] {
				return false
			}
			places[place] = true
		}
		for place := range places {
			if !plan.verify(g, entry, x, place, descendants) {
				return false
			}
		}
	}
	return true
}

// Recheck the original owner and all three coordinates after lowering.
// A whole-header copy cannot be substituted for a slice or vice versa.
func (plan *joinedLoan) validSource(as *ir.AssignStmt, place loan) bool {
	window, saved := plan.windows[as]
	s, sliced := as.Y.(*ir.SliceExpr)
	if !saved {
		return !sliced && joinedSource(as.Y) == place
	}
	return sliced && s.Bounded() && place.root != nil && copySource(s) == place.root &&
		place == whole(place.root) && window == savedWindow(s)
}

func (plan *joinedLoan) verify(g *flowGraph, entry *flowPoint, x *ir.Name, origin loan, descendants ir.NameSet) bool {
	type demand struct {
		point               *flowPoint
		exclusive, conflict bool
		projection          bool // the use requires one particular source
		invalid             bool // an invalid binding still needs a feasible prefix
	}
	type item struct {
		demand
		facts pathFacts
	}
	var work []item
	demandUses := func(name *ir.Name) {
		for _, p := range g.uses[name] {
			as, _ := g.forward.stmt[p].(*ir.AssignStmt)
			if plan.sources[as].root == nil && as != plan.decl {
				work = append(work, item{demand: demand{point: p}})
			}
		}
	}
	// Check a projected bound independently of the forward walk.
	// For each other origin, a path from that binding to the use
	// without an intervening binding would disprove uniqueness.
	for site, root := range plan.origins {
		p := g.forward.events[site]
		if p == nil || projectionHeader(site) != x || !plan.fixedHeaders || !plan.roots[root] {
			return false
		}
		if root != origin.root {
			work = append(work, item{demand: demand{point: p, conflict: true, projection: true}})
		}
	}
	demandUses(x)
	for child := range descendants {
		demandUses(child)
	}
	seen := make(pathTable[demand])
	for len(work) > 0 {
		d := work[len(work)-1]
		work = work[:len(work)-1]
		facts, changed := seen.merge(d.demand, d.facts)
		if !changed {
			continue
		}
		p := d.point
		if !d.invalid {
			as, _ := g.forward.stmt[p].(*ir.AssignStmt)
			if src := plan.sources[as]; src.root != nil {
				if src != origin || !d.conflict {
					continue
				}
				d.invalid = true
			} else if as == plan.decl {
				// A zero header borrows no storage. It cannot justify
				// a projection proved for a particular nonempty root.
				if plan.empty && plan.zeroHeader(x) && !d.projection {
					continue
				}
				d.invalid = true
			} else {
				for _, use := range p.uses {
					if (use.root == x || descendants.Has(use.root)) && !use.read {
						d.exclusive = true
					}
				}
				for _, use := range p.uses {
					if use.root == origin.root && use.intersects(origin) && (!use.read || d.exclusive) {
						d.conflict = true
					}
				}
			}
		}
		// The condition selecting this binding can precede it. Follow
		// its predecessors until a contradiction or the function entry.
		// Once invalid, an earlier binding cannot satisfy this demand.
		if p == entry || len(p.pred) == 0 || d.invalid && len(facts.known) == 0 {
			return false
		}
		for _, prev := range p.pred {
			if before, ok := facts.edge(g.forward, prev, p); ok {
				d.point = prev
				work = append(work, item{d.demand, before})
			}
		}
	}
	return true
}
