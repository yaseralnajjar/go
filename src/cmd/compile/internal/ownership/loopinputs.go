// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
)

// loopInputs finds owner slots whose incoming value is unnecessary at
// a loop header. A slot can still hold an allocation on the first trip
// or on a subset of backedges. Its cleanup therefore remains guarded.
func (c *checker) loopInputs() map[ir.Node][]*ir.Name {
	if c.frame != nil || len(c.deferredSlots) == 0 || !ir.Any(c.fn, func(n ir.Node) bool {
		return n.Op() == ir.OFOR || n.Op() == ir.ORANGE
	}) {
		return nil
	}

	g := newForwardGraph()
	for x := range c.deferredSlots {
		if pointer(x.Type()) && c.independentSlot(x) && c.joined[x] == nil {
			g.uses[x] = nil
		}
	}
	if len(g.uses) == 0 {
		return nil
	}
	f := g.forward
	f.headers = make(map[*flowPoint]ir.Node)
	g.list(c.fn.Body, nil, flowTargets{})
	if !g.valid {
		return nil
	}

	// A range step may itself read a pointer in the assignment target.
	// Start at each read, including the step, and propagate backwards
	// up to a whole-slot replacement. A read after the loop propagates
	// through any path that skips the body.
	optional := make(map[ir.Node][]*ir.Name)
	for x, uses := range g.uses {
		var reads []*flowPoint
		writes := make(map[ir.Node]bool)
		for _, p := range uses {
			if replacesInput(f.stmt[p], x) {
				writes[f.stmt[p]] = true
			} else {
				reads = append(reads, p)
			}
		}
		if len(writes) == 0 {
			continue
		}
		walkLive(x, reads, func(p *flowPoint) bool {
			return !writes[f.stmt[p]]
		})
		for head, loop := range f.headers {
			// Keep the entry state for unrelated loops. A later
			// replacement outside the loop cannot empty this slot.
			if head.seen != x && ir.Any(loop, func(n ir.Node) bool { return writes[n] }) {
				optional[loop] = append(optional[loop], x)
			}
		}
	}
	return optional
}

// Only an unconditional whole-variable write kills the old value.
// In a parallel assignment every right-hand side sees the entry state.
func replacesInput(stmt ir.Node, x *ir.Name) bool {
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		return len(n.Init()) == 0 && replacementSlot(n) == x && n.Y.Op() != ir.ONIL && !ir.Any(n.Y, func(v ir.Node) bool { return v == x })
	case *ir.AssignListStmt:
		if len(n.Init()) != 0 || n.Def || !pointerAssignment(n) || !slices.Contains(n.Lhs, ir.Node(x)) {
			return false
		}
		for _, v := range n.Rhs {
			if ir.Any(v, func(n ir.Node) bool { return n == x }) {
				return false
			}
		}
		return true
	}
	return false
}

// The range expression has already been evaluated. Its backing owner
// must stay live even when it has no explicit reads in the body.
func (c *checker) enterLoop(n ir.Node, root *ir.Name) {
next:
	for _, x := range c.optionalInputs[n] {
		depth := c.live[x]
		if depth <= 0 || x == root || c.observed[x] || !slices.Contains(c.heap, x) {
			continue
		}
		for _, outer := range c.loops {
			if x == outer.rangeRoot {
				continue next
			}
		}
		c.trackSlot(x, depth)
		c.guardDrop(x)
		delete(c.live, x)
	}
}
