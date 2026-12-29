// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// checkCleanup reads the generated instructions backwards, in acquisition
// order. Every exit must discharge exactly the suffix it leaves behind.
// A returned owner keeps its slot, and a pending deferred argument belongs
// to the function even if its registration was inside a nested statement.
func (c *checker) checkCleanup(body ir.Nodes, exit cleanupExit) bool {
	if exit.first < 0 || exit.first > len(c.heap) || exit.frame && exit.first != 0 || !exit.frame && exit.moved != nil {
		return false
	}
	pending := len(exit.moved)
	seen := make(map[*ir.Name]bool)
	for _, p := range c.heap[exit.first:] {
		slot := c.cleanupSlot(p)
		if seen[slot] {
			return false
		}
		seen[slot] = true
		if exit.moved.Has(p) {
			pending--
			continue
		}
		if len(body) == 0 || !c.checkRelease(body[len(body)-1], p) {
			return false
		}
		body = body[:len(body)-1]
		if ownsElements(p.Type()) {
			// The elements must be retired before the backing store.
			if len(body) == 0 || !elementRelease(body[len(body)-1], p) {
				return false
			}
			body = body[:len(body)-1]
		}
	}
	// No release may also discharge a slot that survives this exit.
	if !exit.frame {
		if len(seen) == 0 {
			return len(body) == 0
		}
		for _, p := range c.heap[:exit.first] {
			if seen[c.cleanupSlot(p)] {
				return false
			}
		}
	}
	for _, p := range c.deferredDrops {
		slot := c.cleanupSlot(p)
		if seen[slot] {
			return false
		}
		if !exit.frame {
			continue
		}
		// A conditional registration can leave its saved pointer nil.
		// Slice saves guard the base in the record itself.
		if slot != p || c.growing[p] == nil && !c.guarded[p] {
			return false
		}
		if len(body) == 0 || !c.checkRelease(body[len(body)-1], p) {
			return false
		}
		seen[slot] = true
		body = body[:len(body)-1]
	}
	return len(body) == 0 && pending == 0
}

// Distinct names can refer to one captured pointer or backing record.
func (c *checker) cleanupSlot(p *ir.Name) *ir.Name {
	if record := c.growing[p]; record != nil {
		return record
	}
	return c.dropSlot(p)
}

// A nil operand in generated control flow must not execute any code.
func plainNil(n ir.Node) bool { return ir.IsNil(n) && len(n.Init()) == 0 }

func (c *checker) checkRelease(n ir.Node, p *ir.Name) bool {
	if n == nil || len(n.Init()) != 0 {
		return false
	}
	switch {
	case p.Type().IsPtr():
		slot := c.dropSlot(p)
		if !types.Identical(p.Type(), slot.Type()) {
			return false
		}
		if c.guarded[p] {
			return guardedDrop(n, slot)
		}
		return staticFree(n, slot, p.Type().Elem().Size())
	case p.Type().IsString():
		return releasedString(n) == p
	case p.Type().IsMap():
		return mapRelease(n, p)
	case c.listStorage[p] != nil:
		call, ok := n.(*ir.CallExpr)
		return ok && plainRuntimeCall(call, "ownershipFreeList", 1) && call.Args[0] == p
	case c.growing[p] != nil:
		return sliceRelease(n) == c.growing[p]
	default:
		bytes, ok := c.fixed[p]
		return ok && staticFree(n, p, bytes)
	}
}

func elementRelease(n ir.Node, p *ir.Name) bool {
	call, ok := n.(*ir.CallExpr)
	return ok && p != nil && ownsElements(p.Type()) && plainRuntimeCall(call, elementDestructor(p.Type()), 2) && call.Args[0] == p && len(call.Args[1].Init()) == 0 &&
		bound(call.Args[1], -1) == p.Type().Elem().Elem().Size()
}

func mapRelease(n ir.Node, p *ir.Name) bool {
	clear, ok := n.(*ir.UnaryExpr)
	return ok && clear.Op() == ir.OCLEAR && clear.X == p && len(clear.Init()) == 0
}
