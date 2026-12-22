// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

func currentLength(n ir.Node, x *ir.Name) bool {
	l, ok := n.(*ir.UnaryExpr)
	return ok && l.Op() == ir.OLEN && l.X == x && len(l.Init()) == 0
}

// A full slice expression can cap the caller's copied header at its
// length. The offset and length stay unchanged. The owner still holds
// the entire allocation, including any unused suffix.
func clampCapacity(as *ir.AssignStmt, x *ir.Name) bool {
	if x.Class != ir.PPARAM || x.IsClosureVar() || x.Addrtaken() || as.X != x || as.Def || len(as.Init()) != 0 || !view(x.Type()) {
		return false
	}
	return clipsToLength(as.Y, x)
}

func clipsToLength(v ir.Node, x *ir.Name) bool {
	s, ok := v.(*ir.SliceExpr)
	return ok && s.Op() == ir.OSLICE3 && s.X == x && s.Low == nil && len(s.Init()) == 0 && currentLength(s.High, x) && currentLength(s.Max, x)
}

// A string cursor may only discard a prefix of its current value.
// A mix of cursor movement and arbitrary replacement cannot preserve
// the length facts that dominate reads in a later iteration.
func stringCursor(x *ir.Name) bool {
	if x.Class != ir.PPARAM || x.IsClosureVar() || x.Curfn == nil || x.Addrtaken() || !x.Type().IsString() {
		return false
	}
	return !ir.Any(x.Curfn, func(n ir.Node) bool {
		if cl, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range cl.Func.ClosureVars {
				if v.Canonical() == x {
					return true
				}
			}
		}
		if !writesIndex(n, x, nil) {
			return false
		}
		as, ok := n.(*ir.AssignStmt)
		return !ok || advanceStep(as, x) == 0
	})
}

// A suffix ends at the current length. It may also discard spare
// capacity. The only remaining bounds obligation is 0 <= low <= len(x).
func suffixWindow(s *ir.SliceExpr, x *ir.Name) bool {
	if s.X != x || len(s.Init()) != 0 || s.Low == nil || len(s.Low.Init()) != 0 {
		return false
	}
	switch s.Op() {
	case ir.OSLICE, ir.OSLICESTR:
		return s.Max == nil && (s.High == nil || currentLength(s.High, x))
	case ir.OSLICE3:
		return currentLength(s.High, x) && currentLength(s.Max, x)
	}
	return false
}

// A variable step discards the known minimum length. The bounds
// proof permits zero, so loop progress needs a separate check.
const variableAdvance = -1

// An advancing parameter changes a copy of the caller's header. The
// caller keeps the allocation base, including for a capacity-limited
// suffix. No such transformation is valid on a local drop slot.
func advanceStep(as *ir.AssignStmt, x *ir.Name) int64 {
	if x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() || as.X != x || as.Def || len(as.Init()) != 0 || !view(x.Type()) && !x.Type().IsString() {
		return 0
	}
	s, ok := as.Y.(*ir.SliceExpr)
	if !ok || !suffixWindow(s, x) {
		return 0
	}
	if s.Bounded() {
		if n, _ := countOperand(s); n != nil {
			return variableAdvance
		}
	}
	return max(0, bound(s.Low, -1))
}

func (c *checker) advance(as *ir.AssignStmt, p *ir.Name) bool {
	step := advanceStep(as, p)
	if step == 0 || p.Curfn != c.fn || !p.Type().IsString() && c.live[p] != -1 {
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
	g, entry := joinedGraph(c.fn, nil, nil)
	if !g.valid {
		return false
	}
	steps := make(map[*ir.Name]map[*flowPoint]int64)
	seen := make(map[*ir.AssignStmt]bool)
	var windows countSites
	for point, n := range g.forward.stmt {
		as, ok := n.(*ir.AssignStmt)
		if !ok || c.advances[as] == 0 {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || seen[as] || advanceStep(as, x) != c.advances[as] {
			return false
		}
		if c.advances[as] == variableAdvance {
			if windows.points == nil {
				windows.points = make(map[ir.Node]*flowPoint)
			}
			windows.points[as.Y] = nil
		}
		seen[as] = true
		if steps[x] == nil {
			steps[x] = make(map[*flowPoint]int64)
		}
		steps[x][point] = c.advances[as]
	}
	if len(seen) != len(c.advances) || !windows.verifyAdvances(c.fn) {
		return false
	}
	for x, moves := range steps {
		// Recheck the lowered body independently of the source classification.
		if x.Type().IsString() && !stringCursor(x) {
			return false
		}
		lower := sliceLengths{advances: moves}.minimum(g.forward, entry, x)
		if lower == nil {
			return false
		}
		if x.Type().IsSlice() {
			for point, length := range lower {
				markWindowBounds(g.forward.stmt[point], x, length)
			}
		}
	}
	for as := range seen {
		as.Y.(*ir.SliceExpr).SetBounded(true)
	}
	return true
}

// Replay the same reaching-value proof used for an ordinary slice
// expression. A guard must cover the step and the current header on
// every incoming edge, including backedges. Lowered error tuples need
// a separate proof that recovers the count and status from their ABI.
func (sites *countSites) verifyAdvances(fn *ir.Func) bool {
	if len(sites.points) == 0 {
		return true
	}
	want := len(sites.points)
	values := valueFlow{counts: sites}
	values.analyze(fn)
	if len(sites.uses) != want {
		return false
	}
	var tuples map[*ir.SliceExpr]bool
	for _, use := range sites.uses {
		if use.proven() {
			continue
		}
		if tuples == nil {
			tuples = countWindows(fn)
		}
		if !tuples[use.site.(*ir.SliceExpr)] {
			return false
		}
	}
	return true
}
