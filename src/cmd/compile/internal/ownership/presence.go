// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A table borrow is immutable. A zero-initialized owner qualifies only
// after nullableSlots excludes transfers, aliases and captures. Either
// way a successful nil test is valid until the next store to the name.
type presenceRead struct {
	site ir.Node
	name *ir.Name
}
type presenceReads []presenceRead

type presenceFlow struct {
	sites  map[ir.Node][]*flowPoint
	nested map[*flowPoint][]*ir.LogicalExpr
}

func (a *presenceFlow) record(n ir.Node, p *flowPoint) bool {
	if _, tracked := a.sites[n]; tracked {
		a.sites[n] = append(a.sites[n], p)
	}
	// condition already splits top-level tests. Delay a nested
	// expression until evaluation so the operand walk is not reentered.
	if cond, ok := n.(*ir.LogicalExpr); ok && len(cond.Init()) == 0 {
		if a.nested == nil {
			a.nested = make(map[*flowPoint][]*ir.LogicalExpr)
		}
		a.nested[p] = append(a.nested[p], cond)
		return true
	}
	return false
}

// Build the graph only for functions containing a guarded read.
// Keep every evaluation point, including short-circuit operands.
func (reads presenceReads) graph(fn *ir.Func) (*flowGraph, *flowPoint) {
	g := newForwardGraph()
	reads.attach(g)
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	return g, entry
}

func (reads presenceReads) attach(g *flowGraph) {
	a := &presenceFlow{sites: make(map[ir.Node][]*flowPoint, len(reads))}
	for _, r := range reads {
		a.sites[r.site] = nil
	}
	g.forward.presence = a
}

// Check every occurrence of a field, including hidden operands, before
// rewriting and again on the body handed to walk. For a local slot the
// statement checker can also establish presence from a fresh allocation
// or lower a recoverable nil fault. Only grant it a proof for a unique
// dereference, which is consumed at that exact site.
func (reads presenceReads) verify(fn *ir.Func, c *checker) {
	if len(reads) == 0 {
		return
	}
	g, entry := reads.graph(fn)
	a := g.forward.presence
	for _, r := range reads {
		points := a.sites[r.site]
		if access, ok := r.site.(*ir.StarExpr); ok && zeroSlot(access.X) == r.name {
			if g.valid && len(points) == 1 && g.forward.provesPresent(entry, points[0], r.name) {
				c.recordDerefs(expressionFaults{access})
			}
			continue
		}
		if !g.valid || len(points) == 0 || !g.forward.provesPresent(entry, points[0], r.name) {
			reject(r.site, "lookup may return nil; check the result before reading its fields")
			return
		}
		a.sites[r.site] = points[1:]
	}
}

// Walk backwards from the read. Every path to the definition or
// function entry must cross a non-nil edge for this exact binding.
// Reaching the definition again in a loop invalidates the old fact.
func (f *forwardFlow) provesPresent(entry, read *flowPoint, x *ir.Name) bool {
	return f.provesGuard(entry, read, x, func(test *ir.BinaryExpr, yes bool) bool {
		return nilOperand(test) == x && (test.Op() == ir.ONE && yes || test.Op() == ir.OEQ && !yes)
	})
}

// provesGuard checks a fact about a binding on every path reaching a
// use. Each graph must ask the same question for all uses of a name.
// A join with only one successor cannot convey a branch predicate.
func (f *forwardFlow) provesGuard(entry, read *flowPoint, x *ir.Name, proves func(*ir.BinaryExpr, bool) bool) bool {
	return f.checkGuard(entry, read, x, true, proves)
}

// Independent facts about the same binding must bypass the per-name cache.
func (f *forwardFlow) checkGuard(entry, read *flowPoint, x *ir.Name, cache bool, proves func(*ir.BinaryExpr, bool) bool) bool {
	return f.guardSince(entry, read, x, cache, proves, nil)
}

// A definition can establish a fact itself. Stop only when walking
// back across a completed statement, never at the read being checked:
// arguments of a replacement read the previous value.
func (f *forwardFlow) guardSince(entry, read *flowPoint, x *ir.Name, cache bool, proves func(*ir.BinaryExpr, bool) bool, establishes func(ir.Node) bool) bool {
	return f.guardEdges(entry, read, x, cache, func(n ir.Node, yes bool) bool {
		test, _ := n.(*ir.BinaryExpr)
		return test != nil && proves(test, yes)
	}, establishes)
}

// A bare boolean can also establish a fact about a sibling result.
// Both successor edges must remain distinguishable after graph construction.
// A nil binding requests an entry invariant. The caller must prove
// separately that every definition preserves it. Never cache such a
// proof in the per-binding cache.
func (f *forwardFlow) guardEdges(entry, read *flowPoint, x *ir.Name, cache bool, proves func(ir.Node, bool) bool, establishes func(ir.Node) bool) bool {
	// Cache only completed proofs. A failed query for a local
	// slot must not establish presence for a subsequent query.
	seen := make(map[*flowPoint]bool)
	work := []*flowPoint{read}
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if cache && x != nil && p.seen == x || seen[p] {
			continue
		}
		seen[p] = true
		if establishes != nil && p != read && establishes(f.stmt[p]) {
			continue
		}
		if p == entry {
			return false
		}
		if x != nil && (p.def == x || x.Defn != nil && f.stmt[p] == x.Defn || writesIndex(f.stmt[p], x, nil)) {
			return false
		}
		for _, pred := range p.pred {
			test := f.predicate[pred]
			next := f.next[pred]
			if test != nil && len(next) == 2 && next[0] != next[1] && proves(test, next[0] == p) {
				continue
			}
			work = append(work, pred)
		}
	}
	if cache && x != nil {
		for p := range seen {
			p.seen = x
		}
	}
	return true
}
