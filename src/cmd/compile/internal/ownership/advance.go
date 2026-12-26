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
	if !cursorHeader(x) || as.X != x || as.Def || len(as.Init()) != 0 {
		return false
	}
	return clipsToLength(as.Y, x)
}

func clipsToLength(v ir.Node, x *ir.Name) bool {
	s, ok := v.(*ir.SliceExpr)
	return ok && s.Op() == ir.OSLICE3 && s.X == x && s.Low == nil && len(s.Init()) == 0 && currentLength(s.High, x) && currentLength(s.Max, x)
}

// A local cursor must start from a different header. The actual loan
// and its lifetime are checked separately. An owner is never a cursor.
func cursorHeader(x *ir.Name) bool {
	return view(x.Type()) && !x.IsClosureVar() && !x.Addrtaken() &&
		(x.Class == ir.PPARAM || x.Class == ir.PAUTO && cursorSource(x) != nil)
}

// A prefix assignment sets a length. It must fit a previously visible
// prefix of the same storage on every path. It cannot establish loop
// progress by itself.
func cursorPrefix(as *ir.AssignStmt, x *ir.Name) int64 {
	if !selfPrefix(as, x) || !cursorHeader(x) {
		return -1
	}
	return bound(as.Y.(*ir.SliceExpr).High, -1)
}

// A string cursor stays within one parameter's immutable storage.
// A direct slice can preserve a lower bound. Rebinding to a returned
// view discards all length facts about the preceding generation.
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
		return !ok || advanceStep(as, x) == 0 && !stringRebind(as, x)
	})
}

// Replacing the caller's private header with a returned view cannot
// change the backing owner. It can change both the offset and length,
// including restoring an earlier view. It proves no loop progress.
func stringRebind(as *ir.AssignStmt, x *ir.Name) bool {
	if as.X != x || as.Def || len(as.Init()) != 0 || x.Class != ir.PPARAM ||
		!x.Type().IsString() || x.Addrtaken() || x.IsClosureVar() {
		return false
	}
	y, ok := as.Y.(*ir.Name)
	if !ok || y.Curfn != x.Curfn || y.Addrtaken() {
		return false
	}
	def, _ := y.Defn.(*ir.AssignListStmt)
	call := stringProjection(def, y)
	return call != nil && borrowedStringArg(call) == x && !ir.Reassigned(y)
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

// A cursor changes only a borrowed header. Parameters borrow from the
// caller. A local view must have a distinct source, and the checker
// must separately establish its live loan. Never rebase a drop slot.
func advanceStep(as *ir.AssignStmt, x *ir.Name) int64 {
	if x.Addrtaken() || x.IsClosureVar() || as.X != x || as.Def || len(as.Init()) != 0 {
		return 0
	}
	switch x.Class {
	case ir.PPARAM:
		if !view(x.Type()) && !x.Type().IsString() {
			return 0
		}
	case ir.PAUTO:
		if cursorSource(x) == nil {
			return 0
		}
	default:
		return 0
	}
	s, ok := as.Y.(*ir.SliceExpr)
	if !ok {
		return 0
	}
	if x.Class == ir.PPARAM && view(x.Type()) {
		if lo, _ := intervalCut(s, x); lo != nil {
			return variableAdvance
		}
	}
	if !suffixWindow(s, x) {
		return trimStep(s, x)
	}
	if s.Bounded() {
		if n, _ := countOperand(s); n != nil {
			return variableAdvance
		}
	}
	return max(0, bound(s.Low, -1))
}

// Removing a constant number of elements from either end consumes
// the same length budget. Use the sum only for a plain slice of the
// current header. No extension into spare capacity is permitted.
func trimStep(s *ir.SliceExpr, x *ir.Name) int64 {
	if s.Op() != ir.OSLICE || s.X != x || len(s.Init()) != 0 || s.High == nil ||
		s.Max != nil || s.Low != nil && len(s.Low.Init()) != 0 {
		return 0
	}
	front, back := bound(s.Low, 0), endOffset(s.High, x)
	if front < 0 || back <= 0 || front > maxOwnedBytes-back {
		return 0
	}
	return front + back
}

// A variable prefix retains the allocation base but loses the known
// minimum length. Keep it separate from advanceStep: even a positive
// upper index need not consume any input. verifyAdvances replays both
// endpoint bounds on the lowered graph.
func variablePrefix(as *ir.AssignStmt, x *ir.Name) *ir.Name {
	if !selfPrefix(as, x) || !cursorHeader(x) {
		return nil
	}
	s := as.Y.(*ir.SliceExpr)
	hi, _ := s.High.(*ir.Name)
	if hi == nil || !s.Bounded() {
		return nil
	}
	return hi
}

// cursorUpdate recognizes writes that keep the same storage. A zero
// decrement means a clamp or a prefix. Neither proves loop progress.
func cursorUpdate(as *ir.AssignStmt, x *ir.Name) (int64, bool) {
	if stringRebind(as, x) || variablePrefix(as, x) != nil {
		return variableAdvance, true
	}
	step := advanceStep(as, x)
	return step, step != 0 || clampCapacity(as, x) || cursorPrefix(as, x) >= 0
}

func (c *checker) advance(as *ir.AssignStmt, p *ir.Name) bool {
	step, ok := cursorUpdate(as, p)
	if p.Curfn != c.fn || !ok {
		return false
	}
	if plan := c.joined[p]; plan != nil {
		// A joined cursor borrows the entire source. Its private
		// header owns no storage and never rebases a cleanup slot.
		if !plan.cursorStep(as, p) || c.borrowRoots[p] != p || c.live[p] != 0 {
			return false
		}
	} else if p.Class == ir.PAUTO {
		l := c.reborrows[p]
		if !l.ranged || l.root == nil || c.borrowRoots[p] != l.root || c.live[p] != 0 {
			return false
		}
		if !l.root.Type().IsArray() {
			c.ownerAt(l.root, as)
		}
	} else if !p.Type().IsString() && c.live[p] != -1 {
		return false
	}
	// Clipping capacity changes neither the origin nor the length.
	// A pointer into the old window still has the same offset.
	if !clampCapacity(as, p) && !c.canAdvance(p) {
		return false
	}
	c.recordAdvance(as, step)
	// A constant step preserves the remaining prefix for subsequent
	// calls. Even a clipped window retains this much capacity. A
	// variable step can consume the entire input.
	var remaining int64
	switch {
	case step > 0:
		remaining = max(0, c.extents[p].length-step)
	case step == 0:
		remaining = c.extents[p].length
		if keep := cursorPrefix(as, p); keep >= 0 {
			remaining = keep
		}
	}
	c.setExtent(p, extent{remaining, remaining})
	return true
}

func (c *checker) canAdvance(p *ir.Name) bool {
	// A saved slice with an unknown interval reserves the entire
	// allocation, including every position of the moving header.
	// A pointer or a fixed interval still requires the original base.
	for q, l := range c.reborrows {
		if l.root == p && (!view(q.Type()) || l.hi >= 0) {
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
	return true
}

// Zero records a prefix or a clamp. Its length follows from the
// actual assignment instead of a constant decrement.
func (c *checker) recordAdvance(as *ir.AssignStmt, step int64) {
	if c.advances == nil {
		c.advances = make(map[*ir.AssignStmt]int64)
	}
	c.advances[as] = step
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
		step, tracked := c.advances[as]
		if !ok || !tracked {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || seen[as] {
			return false
		}
		if actual, valid := cursorUpdate(as, x); !valid || actual != step {
			return false
		}
		if step == variableAdvance && !stringRebind(as, x) {
			if lo, _ := intervalCut(as.Y.(*ir.SliceExpr), x); lo != nil {
				if !c.intervals[as.Y.(*ir.SliceExpr)].Visible {
					return false
				}
			} else {
				if windows.points == nil {
					windows.points = make(map[ir.Node]*flowPoint)
				}
				windows.points[as.Y] = nil
			}
		}
		seen[as] = true
		if steps[x] == nil {
			steps[x] = make(map[*flowPoint]int64)
		}
		steps[x][point] = step
	}
	if len(seen) != len(c.advances) || !windows.verifyAdvances(c.fn) {
		return false
	}
	for x, moves := range steps {
		// Recheck the lowered body independently of the source classification.
		if x.Type().IsString() && !stringCursor(x) {
			return false
		}
		proof := sliceLengths{advances: moves}
		if x.Class == ir.PAUTO {
			proof.origin = x.Defn.(*ir.AssignStmt)
			proof.initial = cursorLength(proof.origin.Y)
		}
		lower := proof.minimum(g.forward, entry, x)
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
		window, ok := as.Y.(*ir.SliceExpr)
		if !ok {
			continue // a returned string view has no new slice operation
		}
		window.SetBounded(true)
		if c.lengthWindows != nil && window.Type().IsSlice() {
			c.lengthWindows[window] = as.X.(*ir.Name)
		}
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

// The cursor's initial length may be known from the projection
// itself, a fixed array or an unchanged source header. In particular,
// never use the original make length of a reassigned source.
func cursorLength(v ir.Node) int64 {
	if n := exactSliceLength(v); n >= 0 {
		return n
	}
	s, ok := v.(*ir.SliceExpr)
	if !ok || s.High != nil {
		return 0
	}
	lo := bound(s.Low, 0)
	if lo < 0 {
		return 0
	}
	if a := arrayViewRoot(s); a != nil {
		return max(0, a.Type().NumElem()-lo)
	}
	if x, ok := s.X.(*ir.Name); ok {
		if n := exactSliceLength(x); n >= lo {
			return n - lo
		}
	}
	return 0
}

// A local cursor starts from a projection of one particular header
// or a slice of a fixed array. Returning the immediate source keeps
// every link of a chain independently checkable.
func cursorSource(x *ir.Name) *ir.Name {
	def, ok := x.Defn.(*ir.AssignStmt)
	if !ok || !def.Def || def.X != x || !view(x.Type()) {
		return nil
	}
	if _, src := frameViewBinding(def); src != nil {
		return src
	}
	if v, ok := def.Y.(*ir.SliceExpr); ok && len(v.Init()) == 0 {
		return arrayViewRoot(v)
	}
	return nil
}
