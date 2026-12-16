// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// checkCleanup reads the generated instructions backwards, in acquisition
// order. Every exit must discharge exactly the suffix it leaves behind.
// A returned owner keeps its slot, and a pending deferred argument belongs
// to the function even if its registration was inside a nested statement.
func (c *checker) checkCleanup(body ir.Nodes, from int, moved ir.Node) bool {
	if from < 0 || from > len(c.heap) || moved != nil && from != 0 {
		return false
	}
	// Track physical storage too. Distinct names can designate the same
	// captured pointer or backing array record.
	seen := make(map[*ir.Name]bool)
	for _, p := range c.heap[from:] {
		slot := c.dropSlot(p)
		if record := c.growing[p]; record != nil {
			slot = record
		}
		if seen[slot] {
			return false
		}
		seen[slot] = true
		if p == moved {
			moved = nil
			continue
		}
		if len(body) == 0 || !c.checkRelease(body[len(body)-1], p) {
			return false
		}
		body = body[:len(body)-1]
		if pointerSlice(p.Type()) {
			// The elements must be retired before the backing store.
			if len(body) == 0 || !elementRelease(body[len(body)-1], p) {
				return false
			}
			body = body[:len(body)-1]
		}
	}
	if from == 0 {
		for _, p := range c.deferredDrops {
			if seen[p] || len(body) == 0 || !c.checkRelease(body[len(body)-1], p) {
				return false
			}
			seen[p] = true
			body = body[:len(body)-1]
		}
	}
	return len(body) == 0 && moved == nil
}

func (c *checker) checkRelease(n ir.Node, p *ir.Name) bool {
	if n == nil || len(n.Init()) != 0 {
		return false
	}
	switch {
	case p.Type().IsPtr():
		slot := c.dropSlot(p)
		if c.guarded[p] {
			if !guardedDrop(n, slot) {
				return false
			}
			n = n.(*ir.IfStmt).Body[0]
		}
		return staticFree(n, slot, p.Type().Elem().Size())
	case p.Type().IsString():
		return releasedString(n) == p
	case p.Type().IsMap():
		clear, ok := n.(*ir.UnaryExpr)
		return ok && clear.Op() == ir.OCLEAR && clear.X == p
	case c.listStorage[p] != nil:
		call, ok := n.(*ir.CallExpr)
		return ok && releaseCall(call, "ownershipFreeList", 1) && call.Args[0] == p
	case c.growing[p] != nil:
		return sliceRelease(n) == c.growing[p]
	default:
		bytes, ok := c.fixed[p]
		return ok && staticFree(n, p, bytes)
	}
}

func elementRelease(n ir.Node, p *ir.Name) bool {
	call, ok := n.(*ir.CallExpr)
	return ok && releaseCall(call, "ownershipDropPointers", 2) && call.Args[0] == p && len(call.Args[1].Init()) == 0 &&
		bound(call.Args[1], -1) == p.Type().Elem().Elem().Size()
}
