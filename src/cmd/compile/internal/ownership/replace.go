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
// Local borrows can only name scalar stack roots (see localBorrows), and
// sliceAssign never permits storing a view of a pointer's backing array.
func (c *checker) replaceable(at ir.Node, p *ir.Name) bool {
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
	case c.pinned[p]:
		reject(at, "cannot replace an owner borrowed by defer")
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
	for _, x := range lhs {
		p, ok := x.(*ir.Name)
		if !ok {
			reject(n, "pointer replacement requires whole local variables")
			return n
		}
		if !c.replaceable(n, p) {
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
			if !c.replaceable(n, v) {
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
	for i, x := range lhs {
		p := x.(*ir.Name)
		if p.Defn == n {
			c.declare(p)
			c.heap = append(c.heap, p)
		} else if !moved[p] {
			drops = append(drops, freePointer(pos, save(p)))
		}
		delete(moved, p)
		assign(p, temps[i])
	}
	body = append(body, drops...)
	if problem := verifyReplacement(n, lhs, rhs, body); problem != "" {
		base.FatalfAt(pos, "ownership: invalid pointer replacement: %s", problem)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(ir.TakeInit(n), body...)))
}
