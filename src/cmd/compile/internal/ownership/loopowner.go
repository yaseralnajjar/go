// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Each iteration starts with the owners visible at the header. Record
// only slots that actually move in the body. A break may leave one empty,
// but the condition, post and next iteration require all of them.
type carriedOwner struct {
	depth int
	lost  bool // at least one break can reach the exit without this owner
}

func (c *checker) carry(p *ir.Name, depth, slot int) bool {
	if slot < 0 || c.frame != nil || p.Addrtaken() || p.IsClosureVar() || p.AutoTemp() {
		return false
	}
	if _, captured := c.captureDrops[p]; captured {
		return false
	}
	for i := len(c.loops) - 1; i >= 0; i-- {
		l := &c.loops[i]
		if depth > l.depth {
			break
		}
		// The post runs under the header invariant and must preserve it.
		// A range retains the backing array even after its last explicit use.
		if c.depth <= l.depth || l.rangeRoot == p || slot >= l.firstOwner {
			return false
		}
		if l.carried == nil {
			l.carried = make(map[*ir.Name]carriedOwner)
		}
		if _, exists := l.carried[p]; !exists {
			l.carried[p] = carriedOwner{depth: depth}
		}
	}
	return true
}

// Check explicit continues and implicit backedges alike. Breaks from
// switches and selects have their own join and never arrive here.
func (c *checker) loopEdge(at ir.Node, i int) {
	if c.dead {
		return
	}
	l := &c.loops[i]
	for p, state := range l.carried {
		if c.live[p] == state.depth {
			continue
		}
		if at.Op() != ir.OBREAK {
			reject(at, "cannot move an enclosing owner across a loop backedge")
			return
		}
		state.lost = true
		l.carried[p] = state
	}
}

func (c *checker) loopExit(n ir.Node) {
	c.loopEdge(n, len(c.loops)-1)
	l := &c.loops[len(c.loops)-1]
	for p, state := range l.carried {
		if state.lost {
			delete(c.live, p)
		} else {
			// The loop may execute zero times. Returns and panics do
			// not contribute to the state after the loop.
			c.live[p] = state.depth
		}
	}
	c.loops = c.loops[:len(c.loops)-1]
}

// A conditional move leaves a nil drop slot on the path that moved.
// Reinitializing it must retire the previous occupant on all other paths.
func (c *checker) restoreDepth(p *ir.Name) int {
	if c.live[p] != 0 || !c.guarded[p] || c.pinned[p] || c.observed[p] {
		return 0
	}
	if len(c.loops) != 0 {
		return c.loops[len(c.loops)-1].carried[p].depth
	}
	if c.pending[p] {
		return 1 // reserveOwner only accepts function-scope declarations
	}
	return c.slotDepth[p]
}

// During a blocking receive the old value still belongs to p. A matched
// cancellation can also deliver the new value. Register both slots before
// generating the cancellation exit, then commit only on the normal path.
func (c *checker) refill(n, channel ir.Node, p *ir.Name, depth int) ir.Node {
	pos := n.Pos()
	tmp := typecheck.TempAt(pos, c.fn, p.Type())
	c.heap = append(c.heap, tmp)
	receive := c.exchangePointer(n, channel, tmp, false)
	c.heap = c.heap[:len(c.heap)-1]
	c.live[p] = depth
	body := ir.Nodes{
		receive,
		dropPointer(pos, p, true),
		ir.NewAssignStmt(pos, p, tmp),
	}
	if !verifiedRefill(body, channel, p, tmp) {
		reject(n, "unverified pointer replacement on receive")
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, body))
}
