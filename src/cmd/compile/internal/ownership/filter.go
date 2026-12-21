// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A filter scans a slice once and advances a second cursor by at
// most one per iteration. At the store the cursor is at most the
// read index. On exit it may equal len, including for an empty input.
// Check both the induction and every write before publishing bounds.
func proveFilter(fn *ir.Func) {
	body := fn.Body
	if len(body) < 3 || len(body) > 5 || !viewSignature(fn, ir.OwnershipView{Dynamic: true, Source: firstDataParam(fn)}) {
		return
	}
	s, _ := fn.Type().Param(firstDataParam(fn)).Nname.(*ir.Name)
	if s == nil || s.Curfn != fn || ir.Reassigned(s) {
		return
	}
	if loop, ok := body[1].(*ir.ForStmt); ok {
		proveSuffixFilter(fn, loop, s)
		return
	}
	i, start := cursorInit(fn, body[0])
	if i == nil {
		return
	}
	var scan ir.Nodes
	var j *ir.Name
	switch loop := body[1].(type) {
	case *ir.RangeStmt:
		if !integerLiteral(start, 0) || loop.X != s || !listRangeDecls(loop) || loop.Key == i || loop.Value == i {
			return
		}
		scan = loop.Body
		body = body[2:]
	case *ir.IfStmt:
		// A failed search returns the entire input. Otherwise 0 <= i <
		// len(s), so i+1 fits and is at most len(s).
		if !indexOrMissing(start, s) || !missingReturn(loop, i, s) {
			return
		}
		next, ok := body[2].(*ir.ForStmt)
		if !ok {
			return
		}
		var init ir.Node
		j, init = forwardScan(fn, next, s)
		if j == nil || !unitStep(init, i, ir.OADD) {
			return
		}
		scan = next.Body
		body = body[3:]
	default:
		return
	}
	if filterStep(scan, body, s, i, j) && j != nil {
		scanAccesses(scan[0], s, j)
	}
}

// Compaction can stop at the first duplicate at i, then filter
// s[i:] in place. The inner loop starts at 1 and the outer loop
// cannot resume after the cursor changes. There are at most
// len(s)-i-1 increments before returning the new prefix.
func proveSuffixFilter(fn *ir.Func, outer *ir.ForStmt, s *ir.Name) {
	i, init := forwardScan(fn, outer, s)
	if i == nil || !integerLiteral(init, 1) || len(outer.Body) != 1 {
		return
	}
	branch, ok := outer.Body[0].(*ir.IfStmt)
	if !ok || len(branch.Init()) != 0 || len(branch.Else) != 0 || len(branch.Body) < 3 || writesIndices(ir.Nodes{branch.Cond}, i, nil) {
		return
	}
	def, ok := branch.Body[0].(*ir.AssignStmt)
	if !ok || !def.Def {
		return
	}
	tail, ok := def.X.(*ir.Name)
	if !ok || tail.Curfn != fn || tail.Class != ir.PAUTO || tail.Defn != def || !recordDecl(def, tail) || ir.Reassigned(tail) {
		return
	}
	suffix, ok := def.Y.(*ir.SliceExpr)
	if !ok || suffix.Op() != ir.OSLICE || suffix.X != s || suffix.Low != i || suffix.High != nil || suffix.Max != nil || len(suffix.Init()) != 0 {
		return
	}
	inner, ok := branch.Body[1].(*ir.ForStmt)
	if !ok {
		return
	}
	j, start := forwardScan(fn, inner, tail)
	if j == nil || !integerLiteral(start, 1) || !filterStep(inner.Body, branch.Body[2:], s, i, j) {
		return
	}
	scanAccesses(branch.Cond, s, i)
	suffix.SetBounded(true)
	scanAccesses(inner.Body[0], tail, j)
}

// Both scans start at least at 1. The loop guard supplies the upper
// bound for the current element and its immediate predecessor.
func scanAccesses(n ir.Node, s, j *ir.Name) {
	ir.Visit(n, func(n ir.Node) {
		x, ok := n.(*ir.IndexExpr)
		if ok && x.Op() == ir.OINDEX && x.X == s && len(x.Init()) == 0 && (x.Index == j || unitStep(x.Index, j, ir.OSUB)) {
			x.SetBounded(true)
		}
	})
}

func filterStep(scan, exit ir.Nodes, s, i, j *ir.Name) bool {
	if len(scan) != 1 {
		return false
	}
	test, ok := scan[0].(*ir.IfStmt)
	if !ok || len(test.Body) != 2 || len(test.Else) != 0 {
		return false
	}
	store, ok := test.Body[0].(*ir.AssignStmt)
	if !ok || store.Def || len(store.Init()) != 0 {
		return false
	}
	at, ok := store.X.(*ir.IndexExpr)
	if !ok || at.Op() != ir.OINDEX || at.X != s || at.Index != i || len(at.Init()) != 0 {
		return false
	}
	step := test.Body[1]
	if !increments(step, i) {
		return false
	}
	if ir.Any(test, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE || n != step && writesIndex(n, i, j) }) {
		return false
	}
	if !filterExit(exit, s, i) {
		return false
	}
	at.SetBounded(true)
	return true
}

func cursorInit(fn *ir.Func, n ir.Node) (*ir.Name, ir.Node) {
	as, ok := n.(*ir.AssignStmt)
	if !ok || !as.Def || as.Y == nil || len(as.Y.Init()) != 0 {
		return nil, nil
	}
	x, ok := as.X.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO || x.Defn != as || x.Addrtaken() || x.IsClosureVar() || x.Type() != types.Types[types.TINT] || !recordDecl(as, x) {
		return nil, nil
	}
	return x, as.Y
}

func increments(n ir.Node, i *ir.Name) bool {
	step, ok := n.(*ir.AssignOpStmt)
	return ok && step.X == i && step.AsOp == ir.OADD && len(step.Init()) == 0 && integerLiteral(step.Y, 1)
}

func forwardScan(fn *ir.Func, loop *ir.ForStmt, s *ir.Name) (*ir.Name, ir.Node) {
	if len(loop.Init()) != 1 || loop.Label != nil {
		return nil, nil
	}
	j, start := cursorInit(fn, loop.Init()[0])
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if j == nil || !ok || test.Op() != ir.OLT || test.X != j || len(test.Init()) != 0 || !currentLength(test.Y, s) || !increments(loop.Post, j) {
		return nil, nil
	}
	return j, start
}

// Read the actual callee, including a private generic instantiation.
// Only a range key of this argument or -1 can reach the result.
func indexOrMissing(v ir.Node, s *ir.Name) bool {
	fn := directTarget(v)
	if fn == nil || len(fn.Body) != 2 || fn.Sym().Linkname != "" || fn.Type().Recv() != nil || fn.Type().NumResults() != 1 || fn.Type().Result(0).Type != types.Types[types.TINT] || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	c := v.(*ir.CallExpr)
	p := firstDataParam(fn)
	if !synchronousCallback(c, nil) || p >= len(c.Args) || c.Args[p] != s {
		return false
	}
	x, _ := fn.Type().Param(p).Nname.(*ir.Name)
	r, ok := fn.Body[0].(*ir.RangeStmt)
	if x == nil || x.Curfn != fn || x.Class != ir.PPARAM || !ok || r.X != x || !listRangeDecls(r) || len(r.Body) != 1 {
		return false
	}
	key, ok := r.Key.(*ir.Name)
	if !ok || key.Class != ir.PAUTO || key.Defn != r || key.Curfn != fn || r.Value == key || key.Addrtaken() || writesIndices(r.Body, key, nil) {
		return false
	}
	test, ok := r.Body[0].(*ir.IfStmt)
	if !ok || len(test.Init()) != 0 || len(test.Body) != 1 || len(test.Else) != 0 || singleReturn(test.Body[0]) != key {
		return false
	}
	miss := singleReturn(fn.Body[1])
	return miss != nil && integerLiteral(miss, -1)
}

func missingReturn(test *ir.IfStmt, i, s *ir.Name) bool {
	cmp, ok := test.Cond.(*ir.BinaryExpr)
	return ok && cmp.Op() == ir.OEQ && cmp.X == i && integerLiteral(cmp.Y, -1) && len(cmp.Init()) == 0 && len(test.Init()) == 0 && len(test.Body) == 1 && singleReturn(test.Body[0]) == s && len(test.Else) == 0
}

// Both projections must use the post-loop cursor without any
// intervening write. A clear of the discarded tail is optional.
func filterExit(body ir.Nodes, s, i *ir.Name) bool {
	if len(body) < 1 || len(body) > 2 {
		return false
	}
	prefix, ok := singleReturn(body[len(body)-1]).(*ir.SliceExpr)
	if !ok || prefix.Op() != ir.OSLICE || prefix.X != s || prefix.Low != nil || prefix.High != i || prefix.Max != nil {
		return false
	}
	if len(body) == 2 {
		clear, ok := body[0].(*ir.UnaryExpr)
		if !ok || clear.Op() != ir.OCLEAR || len(clear.Init()) != 0 {
			return false
		}
		tail, ok := clear.X.(*ir.SliceExpr)
		if !ok || tail.Op() != ir.OSLICE || tail.X != s || tail.Low != i || tail.High != nil || tail.Max != nil || len(tail.Init()) != 0 {
			return false
		}
		tail.SetBounded(true)
	}
	prefix.SetBounded(true)
	return true
}
