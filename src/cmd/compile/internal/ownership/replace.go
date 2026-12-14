// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// reserveOwner registers a conditional drop without granting read access.
// Only top-level zero declarations with a later pointer store qualify.
func (c *checker) reserveOwner(as *ir.AssignStmt) bool {
	if c.depth != 1 || c.frame != nil || len(as.Init()) != 1 {
		return false
	}
	d, ok := as.Init()[0].(*ir.Decl)
	if !ok || d.X != as.X || len(d.Init()) != 0 || !c.pending[d.X] {
		return false
	}
	p := d.X
	if p.Curfn != c.fn || p.Class != ir.PAUTO || p.AutoTemp() || p.Addrtaken() || p.IsClosureVar() {
		return false
	}
	if _, captured := c.captureDrops[p]; captured {
		return false
	}
	c.guardDrop(p)
	c.heap = append(c.heap, p)
	c.bindings = append(c.bindings, p)
	return true
}

// replacementSlot excludes declarations, receives and identity relays,
// which already have separate ownership and cancellation checks.
func replacementSlot(n *ir.AssignStmt) *ir.Name {
	p, ok := n.X.(*ir.Name)
	if !ok || p.Defn == n || p.Type() == nil || !pointer(p.Type()) ||
		n.Y == nil || n.Y.Op() == ir.ORECV || relaySource(n.Y) != nil {
		return nil
	}
	return p
}

func pointerAssignment(n *ir.AssignListStmt) bool {
	if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) || len(n.Lhs) == 0 {
		return false
	}
	for _, x := range n.Lhs {
		if ir.IsBlank(x) || x.Type() == nil || !pointer(x.Type()) {
			return false
		}
	}
	return true
}

// replaceable requires an independent cleanup slot. A pending defer or
// range may still read the old generation after a store to the variable.
// A live pointer reborrow forbids the store in inferReborrows. Slice
// assignments cannot retain a view of a pointer's backing array.
func (c *checker) replaceable(at ir.Node, p *ir.Name, destination bool) bool {
	_, captured := c.captureDrops[p]
	switch {
	case p.Class != ir.PAUTO || p.Curfn != c.fn || p.AutoTemp() || p.Addrtaken() || p.IsClosureVar() || captured:
		reject(at, "pointer replacement requires an uncaptured local owner")
	case c.frame != nil:
		reject(at, "cannot transfer or reassign an owner in a fixed allocation frame")
	case p.Defn == at:
		return true
	case c.live[p] <= 0 || !slices.Contains(c.heap, p):
		reject(at, "pointer replacement requires a live heap owner")
	case !destination && (c.observed[p] || c.pinned[p]):
		reject(at, "cannot move an owner borrowed by defer")
	case c.pinned[p] && (at.Op() != ir.OAS || c.depth != 1 || len(c.loops) != 0 || !slices.Contains(c.fn.Body, at)):
		// A conditional store would need a conditional cleanup record.
		// A loop could retain an unbounded number of generations.
		reject(at, "cannot conditionally replace an owner borrowed by defer")
	default:
		for _, loop := range c.loops {
			if loop.rangeRoot == p {
				reject(at, "cannot replace an owner borrowed by range")
				return false
			}
		}
		return true
	}
	return false
}

// replace handles whole pointer slots. On every continuing edge, including
// a loop backedge, each destination owns exactly one allocation. Only a
// source outside the destination set loses its lexical cleanup obligation.
func (c *checker) replace(n ir.Node, lhs, rhs ir.Nodes) ir.Node {
	pos := n.Pos()
	dst := make(map[*ir.Name]bool)
	var maybe map[ir.Node]bool
	for _, x := range lhs {
		p, ok := x.(*ir.Name)
		if !ok {
			reject(n, "pointer replacement requires whole local variables")
			return n
		}
		// An empty or conditionally initialized slot cannot be read.
		// It can receive a new generation if its drop is still registered.
		// A loop might execute zero times, so never export a first store
		// from its body or post statement.
		if c.live[p] == 0 && c.pending[p] && len(c.loops) == 0 &&
			c.guarded[p] && !c.pinned[p] && !c.observed[p] && slices.Contains(c.heap, p) {
			if maybe == nil {
				maybe = make(map[ir.Node]bool)
			}
			maybe[p] = true
		} else if !c.replaceable(n, p, true) {
			return n
		}
		dst[p] = true
	}

	// Check all operands in the entry state. Neither a fresh allocation
	// nor a synchronous borrower consumes a sibling's input.
	before := base.Errors()
	moved := make(map[*ir.Name]bool)
	for i, v := range rhs {
		if !types.Identical(lhs[i].Type(), v.Type()) || len(v.Init()) != 0 {
			reject(n, "pointer replacement requires matching pointer types")
			return n
		}
		switch v := v.(type) {
		case *ir.Name:
			if moved[v] {
				reject(n, "cannot transfer the same owner twice")
				return n
			}
			// A late-bound capture follows the slot. A simultaneous
			// replacement preserves it across a transfer, whereas a
			// snapshot must keep the old allocation until its defer.
			if !c.replaceable(n, v, dst[v] && !c.pinned[v]) {
				return n
			}
			moved[v] = true
		case *ir.CallExpr:
			if relaySource(v) != nil || !freshPointerCall(v, true) {
				reject(n, "pointer replacement requires a fresh result")
				return n
			}
			c.call(v, false)
			c.replacementCalls = append(c.replacementCalls, v)
		default:
			if v.Op() != ir.ONEW || !c.acquire(v, true) {
				reject(n, "pointer replacement requires a fresh allocation or a live owner")
				return n
			}
		}
	}
	if base.Errors() != before {
		return n
	}

	var body, drops ir.Nodes
	assign := func(p *ir.Name, v ir.Node) {
		body = append(body, typecheck.Stmt(ir.NewAssignStmt(pos, p, v)))
	}
	save := func(v ir.Node) *ir.Name {
		tmp := typecheck.TempAt(pos, c.fn, v.Type())
		assign(tmp, v)
		return tmp
	}
	// Every right-hand side runs once, before any store. No operand can
	// change the binding of a whole, unaliased local pointer.
	temps := make([]*ir.Name, len(rhs))
	for i, v := range rhs {
		if v.Op() == ir.ONEW {
			v = heapNew(v)
		}
		temps[i] = save(v)
		if c.signals.owner(directTarget(v)) {
			var rollback ir.Nodes
			for j := i - 1; j >= 0; j-- {
				// Names still belong to their original slots. No store has
				// occurred yet, even for a repeated destination.
				if rhs[j].Op() != ir.ONAME {
					rollback.Append(freePointer(pos, temps[j]))
				}
			}
			last := len(body) - 1
			body[last] = c.guardAcquisition(body[last].(*ir.AssignStmt), rollback)
		}
	}
	if base.Errors() != before {
		return n
	}
	for _, v := range rhs {
		if p, ok := v.(*ir.Name); ok && !dst[p] {
			if _, _, ok := c.move(n, p); !ok {
				return n
			}
			c.guardDrop(p)
			assign(p, ir.NewNilExpr(pos, p.Type()))
		}
	}

	// A repeated destination displaces the preceding store, even when
	// the original generation moved into another operand (as in a swap).
	var retained *ir.Name
	for i, x := range lhs {
		p := x.(*ir.Name)
		if p.Defn == n {
			c.declare(p)
			c.heap = append(c.heap, p)
		} else if c.pinned[p] {
			// Save this generation exactly once, even if several defers
			// refer to it. Later stores can release the next generation
			// normally until another defer takes a snapshot.
			retained = save(p)
			c.heap = append(c.heap, retained)
			delete(c.pinned, p)
		} else if !moved[p] {
			drops = append(drops, dropPointer(pos, save(p), maybe[p] && c.live[p] == 0))
		}
		if maybe[p] {
			c.live[p] = 1 // reserveOwner only accepts function-scope declarations
		}
		delete(moved, p)
		assign(p, temps[i])
	}
	body = append(body, drops...)
	if problem := verifyReplacement(n, lhs, rhs, body, retained, maybe); problem != "" {
		base.FatalfAt(pos, "ownership: invalid pointer replacement: %s", problem)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(ir.TakeInit(n), body...)))
}
