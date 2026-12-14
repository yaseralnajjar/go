// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

func currentLength(n ir.Node, x *ir.Name) bool {
	l, ok := n.(*ir.UnaryExpr)
	return ok && l.Op() == ir.OLEN && l.X == x && len(l.Init()) == 0
}

// An advancing parameter changes a copy of the caller's header. The
// caller keeps the allocation base, including for a capacity-limited
// suffix. No such transformation is valid on a local drop slot.
func advanceBy(as *ir.AssignStmt, x *ir.Name) int64 {
	if x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() || as.X != x || as.Def || len(as.Init()) != 0 || !view(x.Type()) {
		return 0
	}
	s, ok := as.Y.(*ir.SliceExpr)
	if !ok || s.X != x || len(s.Init()) != 0 || s.Low == nil || len(s.Low.Init()) != 0 {
		return 0
	}
	switch s.Op() {
	case ir.OSLICE:
		if s.Max != nil || s.High != nil && !currentLength(s.High, x) {
			return 0
		}
	case ir.OSLICE3:
		if !currentLength(s.High, x) || !currentLength(s.Max, x) {
			return 0
		}
	default:
		return 0
	}
	return max(0, bound(s.Low, -1))
}

func (c *checker) advance(as *ir.AssignStmt, p *ir.Name) bool {
	step := advanceBy(as, p)
	if step == 0 || p.Curfn != c.fn || c.live[p] != -1 {
		return false
	}
	// Offsets for stored loans refer to the original header. Do not
	// compare them with offsets relative to an advanced base.
	for _, l := range c.reborrows {
		if l.root == p {
			return false
		}
	}
	for _, plan := range c.joined {
		if plan.roots[p] {
			return false
		}
	}
	for _, loop := range c.loops {
		if loop.rangeRoot == p {
			return false
		}
	}
	if c.advances == nil {
		c.advances = make(map[*ir.AssignStmt]int64)
	}
	c.advances[as] = step
	c.setExtent(p, extent{})
	return true
}

// Replay the length proof on the lowered graph. In particular, a post
// statement must fit on every incoming continue edge. Only mark a slice
// bounded after the graph accounts for each approved assignment.
func (c *checker) verifyAdvances() bool {
	g, entry := joinedGraph(c.fn, nil)
	if !g.valid {
		return false
	}
	steps := make(map[*ir.Name]map[*flowPoint]int64)
	seen := make(map[*ir.AssignStmt]bool)
	for point, n := range g.forward.stmt {
		as, ok := n.(*ir.AssignStmt)
		if !ok || c.advances[as] == 0 {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || seen[as] || advanceBy(as, x) != c.advances[as] {
			return false
		}
		seen[as] = true
		if steps[x] == nil {
			steps[x] = make(map[*flowPoint]int64)
		}
		steps[x][point] = c.advances[as]
	}
	if len(seen) != len(c.advances) {
		return false
	}
	for x, moves := range steps {
		if !validSliceCuts(g.forward, entry, x, nil, moves) {
			return false
		}
	}
	for as := range seen {
		as.Y.(*ir.SliceExpr).SetBounded(true)
	}
	return true
}
