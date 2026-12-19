// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A checked local slice (including a lowered chain) can serve as the
// loop counter. The slice checker proved the cuts are in bounds. Here
// we must also prove the header never grows and that no backedge can
// bypass every cut. Returning or breaking needs no progress.
func boundedTruncation(fn *ir.Func, loop *ir.ForStmt) bool {
	x, minimum, _ := lengthBounds(loop.Cond)
	if minimum <= 0 || !x.Type().IsSlice() || x.Curfn != fn || x.Class != ir.PAUTO || x.Addrtaken() || x.IsClosureVar() ||
		len(loop.Init()) != 0 || ir.Any(loop.Cond, func(n ir.Node) bool { return len(n.Init()) != 0 }) {
		return false
	}

	// Match all writes, including initializers and range targets, to
	// explicit steps in the graph. A hidden assignment is not a step.
	writes := 0
	if ir.Any(loop, func(n ir.Node) bool {
		if n.Op() == ir.OCLOSURE || n.Op() == ir.OGOTO {
			return true
		}
		if writesIndex(n, x, nil) {
			writes++
			_, ok := n.(*ir.AssignStmt)
			return !ok
		}
		return false
	}) || writes == 0 {
		return false
	}

	g := newForwardGraph()
	back := new(flowPoint)
	post := back
	if loop.Post != nil {
		post = g.stmt(loop.Post, back, flowTargets{})
	}
	entry := g.list(loop.Body, post, flowTargets{}.enter(loop.Label, nil, post))
	if !g.valid {
		return false
	}
	for p, n := range g.forward.stmt {
		as, ok := n.(*ir.AssignStmt)
		if !ok || as.X != x {
			continue
		}
		if !shortensSlice(fn, g.forward, p, as, x, minimum) {
			return false
		}
		writes--
	}
	if writes != 0 {
		return false
	}

	// Walk backwards from the next condition to the first decrease on
	// each path. The start of this iteration must be unreachable.
	work := []*flowPoint{back}
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if p.seen == x {
			continue
		}
		p.seen = x
		if as, ok := g.forward.stmt[p].(*ir.AssignStmt); ok && as.X == x {
			continue
		}
		if p == entry {
			return false
		}
		work = append(work, p.pred...)
	}
	return true
}

func shortensSlice(fn *ir.Func, f *forwardFlow, p *flowPoint, as *ir.AssignStmt, x *ir.Name, minimum int64) bool {
	v, ok := as.Y.(*ir.SliceExpr)
	if !ok || as.Def || len(as.Init()) != 0 || v.Op() != ir.OSLICE || !v.Bounded() || v.X != x || len(v.Init()) != 0 ||
		v.Low != nil && !integerLiteral(v.Low, 0) || v.Max != nil {
		return false
	}
	high := v.High
	if pointerSlice(x.Type()) {
		// The drop and reslice must use the very same saved endpoint.
		if len(p.pred) != 1 || borrowRuntimeCall(f.stmt[p.pred[0]]) != "ownershipDropPointers" {
			return false
		}
		high = pointerCut(fn, f, p.pred[0], as)
	}
	return high != nil && len(high.Init()) == 0 && (integerLiteral(high, 0) || fromEnd(high, x, minimum))
}
