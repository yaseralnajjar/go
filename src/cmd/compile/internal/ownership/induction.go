// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"slices"
)

// LoopProgress checks each loop before walk. A goroutine must finish
// or yield in finite time. The linker checks all reachable callees.
func LoopProgress(fn *ir.Func, loop *ir.ForStmt) bool {
	c := checker{fn: fn}
	c.loopIndices(loop)
	if len(c.indices) != 0 || c.scanCounter(loop) != nil || boundedAdvance(fn, loop) || countedLoop(fn, loop) || boundedTruncation(fn, loop) {
		return true
	}
	lo, _, _ := c.bisection(loop)
	if lo != nil {
		return true
	}
	lo, _, _ = c.parameterBisection(loop)
	return lo != nil || boundedCursorLoop(fn, loop) || boundedReadLoop(fn, loop) || c.forwardProgress(loop) || scheduledLoop(loop)
}

// Every backedge must consume a nonempty prefix of the same
// parameter. A post statement runs even on continue. A cut at the
// end of the body is equivalent only if nothing can jump past it.
// verifyAdvances has already checked the slice bounds. Recheck the
// step and guard and rule out any other write to the header.
func boundedAdvance(fn *ir.Func, loop *ir.ForStmt) bool {
	if len(loop.Init()) != 0 {
		return false
	}
	body, step := loop.Body, loop.Post
	if step == nil && len(body) > 0 {
		last := len(body) - 1
		body, step = body[:last], body[last]
	}
	cut, ok := step.(*ir.AssignStmt)
	if !ok {
		return false
	}
	x, ok := cut.X.(*ir.Name)
	if !ok || x.Curfn != fn {
		return false
	}
	width := advanceBy(cut, x)
	if width <= 0 || !cut.Y.(*ir.SliceExpr).Bounded() {
		return false
	}
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 || !currentLength(test.X, x) || len(test.Y.Init()) != 0 {
		return false
	}
	n := bound(test.Y, -1)
	if !(test.Op() == ir.OGE && n >= width || test.Op() == ir.OGT && n >= width-1) {
		return false
	}
	if loop.Post == nil {
		for _, stmt := range body {
			if ir.Any(stmt, func(n ir.Node) bool { return n.Op() == ir.OCONTINUE || n.Op() == ir.OGOTO }) {
				return false
			}
		}
	}
	return !writesIndices(body, x, nil)
}

// A private slice may grow before or after traversal. A direct
// len in the induction expression is stable if there is no way to write
// the header during this loop. A saved length may predate a truncation.
func (c *checker) inductionHeader(n ir.Node, body ir.Nodes) *ir.Name {
	if length, ok := n.(*ir.UnaryExpr); ok && length.Op() == ir.OLEN && len(length.Init()) == 0 {
		if s, ok := length.X.(*ir.Name); ok && (view(s.Type()) || pointerSlice(s.Type())) && s.Curfn == c.fn &&
			s.Class == ir.PAUTO && !s.IsClosureVar() && !s.Addrtaken() && !writesIndices(body, s, nil) {
			return s
		}
	}
	return c.stableHeader(n)
}

// loopIndices proves unit-stride indices on entry to the body. Increasing
// indices start nonnegative and may advance only below len. Decreasing
// indices start below len and may retreat only at or above zero. Neither
// step can overflow an int, including when len is zero or MaxInt.
func (c *checker) loopIndices(loop *ir.ForStmt) {
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 || len(loop.Init()) != 1 || loop.Post == nil || len(loop.Post.Init()) != 0 {
		return
	}
	def := loop.Init()[0]
	admit := func(header *ir.Name, indices ...ir.Node) {
		if header == nil {
			return
		}
		for _, x := range indices {
			i, ok := x.(*ir.Name)
			if !ok || i.Class != ir.PAUTO || i.Curfn != c.fn || i.Defn != def || i.Addrtaken() || !i.Type().IsKind(types.TINT) {
				return
			}
		}
		for _, x := range indices {
			i := x.(*ir.Name)
			c.indices = append(c.indices, indexFact{i, nil}, indexFact{i, header})
		}
	}
	last := func(n ir.Node) *ir.Name {
		sub, ok := n.(*ir.BinaryExpr)
		if !ok || sub.Op() != ir.OSUB || len(sub.Init()) != 0 || !integerLiteral(sub.Y, 1) {
			return nil
		}
		return c.inductionHeader(sub.X, loop.Body)
	}
	switch init := def.(type) {
	case *ir.AssignStmt:
		post, ok := loop.Post.(*ir.AssignOpStmt)
		if !ok || !init.Def || init.X != test.X || post.X != init.X || !integerLiteral(post.Y, 1) {
			return
		}
		if writesIndices(loop.Body, init.X, nil) {
			header := c.inductionHeader(test.Y, loop.Body)
			if steppedScan(c.fn, loop, header) {
				admit(header, init.X)
			}
			return
		}
		switch {
		case post.AsOp == ir.OADD && test.Op() == ir.OLT && bound(init.Y, -1) >= 0:
			admit(c.inductionHeader(test.Y, loop.Body), init.X)
		case post.AsOp == ir.OSUB && (test.Op() == ir.OGE && (integerLiteral(test.Y, 0) || integerLiteral(test.Y, 1)) || test.Op() == ir.OGT && integerLiteral(test.Y, 0)):
			admit(last(init.Y), init.X)
		}
	case *ir.AssignListStmt:
		// i,j := 0,len(s)-1; i<j; i,j = i+1,j-1 maintains
		// 0 <= i < j < len(s) on every body entry.
		post, ok := loop.Post.(*ir.AssignListStmt)
		if !ok || !init.Def || post.Def || init.Op() != ir.OAS2 || post.Op() != ir.OAS2 ||
			len(init.Lhs) != 2 || len(init.Rhs) != 2 || len(post.Rhs) != 2 || !slices.Equal(init.Lhs, post.Lhs) {
			return
		}
		i, j := init.Lhs[0], init.Lhs[1]
		if test.Op() != ir.OLT || test.X != i || test.Y != j || !integerLiteral(init.Rhs[0], 0) ||
			!unitStep(post.Rhs[0], i, ir.OADD) || !unitStep(post.Rhs[1], j, ir.OSUB) || writesIndices(loop.Body, i, j) {
			return
		}
		admit(last(init.Rhs[1]), i, j)
	}
}

func unitStep(n, x ir.Node, op ir.Op) bool {
	b, ok := n.(*ir.BinaryExpr)
	return ok && b.Op() == op && len(b.Init()) == 0 && b.X == x && integerLiteral(b.Y, 1)
}

// These induction variables are local scalars with no address taken.
// Also rule out nested captures, parallel assignments and range targets.
func writesIndices(body ir.Nodes, i, j ir.Node) bool {
	for _, stmt := range body {
		if ir.Any(stmt, func(n ir.Node) bool {
			return n.Op() == ir.OCLOSURE || writesIndex(n, i, j)
		}) {
			return true
		}
	}
	return false
}

func writesIndex(n, i, j ir.Node) bool {
	return writesTarget(n, func(x ir.Node) bool { return x != nil && (x == i || x == j) })
}

// writesTarget visits direct destinations in evaluation order until
// target reports a match. Aliases require a separate address check.
func writesTarget(n ir.Node, target func(ir.Node) bool) bool {
	switch n := n.(type) {
	case *ir.AssignStmt:
		return target(n.X)
	case *ir.AssignListStmt:
		return slices.ContainsFunc(n.Lhs, target)
	case *ir.AssignOpStmt:
		return target(n.X)
	case *ir.RangeStmt:
		return target(n.Key) || target(n.Value)
	}
	return false
}

// A scan may keep its counter after the loop, as in utf8.RuneCount.
// A unit step below len always progresses without overflow, even on
// continue. This establishes termination regardless of the initial
// value. Removing an index check additionally requires a lower bound.
func (c *checker) scanCounter(loop *ir.ForStmt) *ir.Name {
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.OLT || len(test.Init()) != 0 || len(loop.Init()) != 0 {
		return nil
	}
	i, ok := test.X.(*ir.Name)
	if !ok || i.Curfn != c.fn || i.Class != ir.PAUTO || i.Addrtaken() || i.IsClosureVar() || !i.Type().IsKind(types.TINT) {
		return nil
	}
	post, ok := loop.Post.(*ir.AssignOpStmt)
	if !ok || post.X != i || post.AsOp != ir.OADD || !integerLiteral(post.Y, 1) || len(post.Init()) != 0 {
		return nil
	}
	if c.stableHeader(test.Y) == nil || writesIndices(loop.Body, i, nil) {
		return nil
	}
	return i
}

// Only the immediately preceding store can seed this proof. Its
// value dominates the test but need not be less than len until the
// true edge. Discard the fact on exit, including a break edge.
func (c *checker) scanStatement(prev ir.Node, slot *ir.Node) {
	loop := (*slot).(*ir.ForStmt)
	if as, ok := prev.(*ir.AssignStmt); ok && as.Op() == ir.OAS && (as.Y == nil || bound(as.Y, -1) >= 0) {
		if i := c.scanCounter(loop); i != nil && as.X == i {
			mark := len(c.indices)
			c.indices = append(c.indices, indexFact{i, nil})
			c.stmt(slot, true)
			c.indices = c.indices[:mark]
			return
		}
	}
	c.stmt(slot, true)
}

// An increasing scan may start at a computed offset. Progress does
// not need a lower bound. The guard prevents overflow of the step.
// A write confined to a returning arm cannot affect the backedge.
func (c *checker) forwardProgress(loop *ir.ForStmt) bool {
	cond, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok {
		return false
	}
	s := c.stableHeader(cond.Y)
	if s == nil {
		return false
	}
	i, _ := forwardScan(c.fn, loop, s)
	if i == nil {
		return false
	}
	if !writesIndices(loop.Body, i, nil) {
		return true
	}
	if len(loop.Body) != 1 {
		return false
	}
	branch, ok := loop.Body[0].(*ir.IfStmt)
	if !ok || len(branch.Init()) != 0 || len(branch.Else) != 0 || len(branch.Body) == 0 || branch.Body[len(branch.Body)-1].Op() != ir.ORETURN || writesIndices(ir.Nodes{branch.Cond}, i, nil) {
		return false
	}
	return !ir.Any(branch, func(n ir.Node) bool {
		return n.Op() == ir.OCONTINUE || n.Op() == ir.OGOTO || n.Op() == ir.OCLOSURE
	})
}
