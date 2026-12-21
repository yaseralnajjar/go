// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Each loop crossed by a move must keep the original cleanup slot
// until the loop exits. A range also retains its backing array.
func (c *checker) carry(p *ir.Name, depth, slot int) bool {
	// A slice allocation record remains in the cleanup order even
	// after the backing array is moved. As with a pointer slot,
	// loopExit requires every backedge to restore the entry state.
	recorded := c.frame[p] != nil && c.growing[p] != nil && fixedSlice(p.Type())
	if slot < 0 || !recorded && (c.frame != nil || !c.independentSlot(p)) {
		return false
	}
	for i := len(c.loops) - 1; i >= 0; i-- {
		l := &c.loops[i]
		if depth > l.depth {
			break
		}
		if l.rangeRoot == p || slot >= l.firstOwner {
			return false
		}
	}
	return true
}

// A continue and normal completion of the body both enter the post.
// Breaks bypass it. Check the post once, with just the facts common
// to all paths that execute it.
func (c *checker) loopPost(loop ir.Node) {
	l := &c.loops[len(c.loops)-1]
	c.ownerState.join(l.next, l.depth)
	n, ok := loop.(*ir.ForStmt)
	if !ok || n.Post == nil {
		return
	}
	var replace bool
	switch post := n.Post.(type) {
	case *ir.AssignStmt:
		replace = replacementSlot(post) != nil
	case *ir.AssignListStmt:
		replace = pointerAssignment(post)
	}
	n.Post = c.stmt(n.Post, replace)
}

// The entry facts must be inductive. An empty slot may become occupied
// on the backedge, but the header cannot assume that store took place.
// Conversely, a deferred loan must already be known when checking the
// first iteration if it can constrain a later iteration.
func (c *checker) loopExit(n ir.Node, entry ownerState) {
	l := &c.loops[len(c.loops)-1]
	if !c.dead {
		for p, depth := range entry.live {
			if c.live[p] != depth {
				reject(n, "cannot move an enclosing owner across a loop backedge")
				break
			}
		}
		for p := range c.pinned {
			if !entry.pinned[p] {
				reject(n, "cannot carry a new deferred borrow across a loop backedge")
				break
			}
		}
		for p := range c.observed {
			if !entry.observed[p] {
				reject(n, "cannot carry a new deferred capture across a loop backedge")
				break
			}
		}
	}
	// Only a condition or an exhausted range can leave without a
	// break. An unconditional for has exactly its explicit break edges.
	if loop, ok := n.(*ir.ForStmt); !ok || loop.Cond != nil {
		entry.join(l.exit, l.depth)
		c.ownerState = entry
	} else if l.exit.live != nil {
		c.ownerState = l.exit
	} else {
		c.ownerState = entry
		c.dead = true
	}
	c.loops = c.loops[:len(c.loops)-1]
}

// A conditional move leaves a nil drop slot on the path that moved.
// Reinitializing it must retire the previous occupant on all other paths.
func (c *checker) restoreDepth(p *ir.Name) int {
	if c.live[p] != 0 || !c.guarded[p] || c.observed[p] {
		return 0
	}
	// A deferred argument on one edge and a move on another
	// can meet at an empty slot. Only a reserved retention slot
	// can preserve the argument while the owner is replaced.
	if c.pinned[p] && c.deferredSlots[p].slot == nil {
		return 0
	}
	return c.slotDepth[p]
}
