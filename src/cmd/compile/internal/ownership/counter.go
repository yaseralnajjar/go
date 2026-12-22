// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"go/token"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// counterStep recognizes a single positive constant step in either
// direction. Callers separately check for other writes and overflow.
func counterStep(fn *ir.Func, loop *ir.ForStmt) (*ir.Name, ir.Op, ir.Node) {
	if loop.Post == nil || len(loop.Post.Init()) != 0 {
		return nil, ir.OXXX, nil
	}
	var dst, step ir.Node
	var op ir.Op
	switch post := loop.Post.(type) {
	case *ir.AssignOpStmt:
		dst, op, step = post.X, post.AsOp, post.Y
	case *ir.AssignStmt:
		add, ok := post.Y.(*ir.BinaryExpr)
		if !ok || post.X != add.X || len(add.Init()) != 0 {
			return nil, ir.OXXX, nil
		}
		dst, op, step = post.X, add.Op(), add.Y
	default:
		return nil, ir.OXXX, nil
	}
	i, ok := dst.(*ir.Name)
	if !ok || i.Curfn != fn || i.Class != ir.PAUTO && i.Class != ir.PPARAM ||
		i.Addrtaken() || i.IsClosureVar() || !i.Type().IsInteger() ||
		op != ir.OADD && op != ir.OSUB || len(step.Init()) != 0 || !ir.IsConst(step, constant.Int) ||
		!types.Identical(i.Type(), step.Type()) || constant.Sign(step.Val()) <= 0 {
		return nil, ir.OXXX, nil
	}
	return i, op, step
}

// countedLoop proves that every reachable counter update is strictly
// monotone in a finite integer type. Guards can appear on the loop
// header, on separate branches, or before a continue. This proves no
// bounds on accesses within the loop.
func countedLoop(fn *ir.Func, loop *ir.ForStmt) bool {
	i, op, step := counterStep(fn, loop)
	if i == nil {
		return false
	}
	if writesIndices(loop.Body, i, nil) || ir.Any(loop.Cond, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE || writesIndex(n, i, nil) }) {
		return false
	}
	proves := func(test *ir.BinaryExpr, yes bool) bool {
		cmp, operand := counterBound(test, yes, i)
		if cmp == ir.OXXX {
			return false
		}
		limit := counterLimit(operand, op)
		return counterProgress(uint(i.Type().Size()*8), i.Type().IsSigned(), cmp, op, limit, step.Val())
	}
	// A simple header guard dominates every body path. Avoid building
	// a second graph for the common counted loop.
	if test, ok := loop.Cond.(*ir.BinaryExpr); ok && proves(test, true) {
		return true
	}

	g := newForwardGraph()
	post, exit := new(flowPoint), new(flowPoint)
	body := g.list(loop.Body, post, flowTargets{}.enter(loop.Label, exit, post))
	entry := g.condition(new(flowPoint), loop.Cond, body, exit)
	if !g.valid {
		return false
	}
	if g.forward.provesGuard(entry, post, i, proves) {
		return true
	}

	// A unit step also cannot skip a fixed endpoint. The initial
	// value must lie on the approaching side and no other assignment
	// can move it past the endpoint, even between loop invocations.
	def, ok := i.Defn.(*ir.AssignStmt)
	if !ok || !def.Def || def.X != i || def.Y == nil || !ir.IsConst(def.Y, constant.Int) || !integerLiteral(step, 1) {
		return false
	}
	var endpoint constant.Value
	reaches := func(test *ir.BinaryExpr, yes bool) bool {
		if len(test.Init()) != 0 || test.Op() != ir.OEQ && test.Op() != ir.ONE || yes != (test.Op() == ir.ONE) {
			return false
		}
		x, y := test.X, test.Y
		if y == i {
			x, y = y, x
		}
		if x != i || len(y.Init()) != 0 || !ir.IsConst(y, constant.Int) || !types.Identical(i.Type(), y.Type()) {
			return false
		}
		if endpoint == nil {
			endpoint = y.Val()
		}
		return constant.Compare(y.Val(), token.EQL, endpoint)
	}
	if !g.forward.provesGuard(entry, post, i, reaches) || endpoint == nil {
		return false
	}
	dir := token.LEQ
	if op == ir.OSUB {
		dir = token.GEQ
	}
	return constant.Compare(def.Y.Val(), dir, endpoint) && !ir.Any(fn, func(n ir.Node) bool {
		return n != def && n != loop.Post && writesIndex(n, i, nil)
	})
}

// Normalize a comparison on either branch to put the counter on
// the left. Keep the operand for callers that prove it invariant.
func counterBound(test *ir.BinaryExpr, yes bool, i *ir.Name) (ir.Op, ir.Node) {
	switch test.Op() {
	case ir.OLT, ir.OLE, ir.OGT, ir.OGE:
	default:
		return ir.OXXX, nil
	}
	if len(test.Init()) != 0 || len(test.X.Init()) != 0 || len(test.Y.Init()) != 0 {
		return ir.OXXX, nil
	}
	x, y := test.X, test.Y
	less := yes == (test.Op() == ir.OLT || test.Op() == ir.OLE)
	strict := yes == (test.Op() == ir.OLT || test.Op() == ir.OGT)
	if y == i {
		x, y = y, x
		less = !less
	}
	if x != i || !types.Identical(i.Type(), y.Type()) {
		return ir.OXXX, nil
	}
	switch {
	case less && strict:
		return ir.OLT, y
	case less:
		return ir.OLE, y
	case strict:
		return ir.OGT, y
	default:
		return ir.OGE, y
	}
}

// The operand can change on every trip. Use the extreme of its range
// in the direction of travel, never its initial value. A nil bound
// leaves only the range of the counter type.
func counterLimit(operand ir.Node, op ir.Op) constant.Value {
	if ir.IsConst(operand, constant.Int) {
		return operand.Val()
	}
	hi := countLimit(operand)
	if hi < 0 {
		return nil
	}
	if op == ir.OSUB {
		return constant.MakeInt64(0)
	}
	return constant.MakeInt64(hi)
}

// Check the last possible step in mathematical integers, before
// narrowing to the counter type. A strict comparison leaves one
// extra unit of headroom even when the bound changes on every trip.
func counterProgress(width uint, signed bool, test, op ir.Op, limit, step constant.Value) bool {
	up := op == ir.OADD
	if constant.Sign(step) <= 0 || !(up && (test == ir.OLT || test == ir.OLE) || op == ir.OSUB && (test == ir.OGT || test == ir.OGE)) {
		return false
	}
	one := constant.MakeInt64(1)
	if test == ir.OLT || test == ir.OGT {
		step = constant.BinaryOp(step, token.SUB, one)
	}
	if limit == nil {
		return constant.Sign(step) == 0
	}
	if signed {
		width--
	}
	edge := constant.Shift(one, token.SHL, width)
	if up {
		return constant.Compare(constant.BinaryOp(limit, token.ADD, step), token.LSS, edge)
	}
	low := constant.MakeInt64(0)
	if signed {
		low = constant.UnaryOp(token.SUB, edge, 0)
	}
	return constant.Compare(constant.BinaryOp(limit, token.SUB, step), token.GEQ, low)
}

// counterInterval bounds a counter only inside its loop body. The
// initializer establishes one end of the interval and the current
// comparison establishes the other. No update may wrap across it.
func counterInterval(fn *ir.Func, loop *ir.ForStmt) (*ir.Name, indexInterval) {
	if len(loop.Init()) != 1 {
		return nil, indexInterval{}
	}
	i, op, step := counterStep(fn, loop)
	init, ok := loop.Init()[0].(*ir.AssignStmt)
	if i == nil || !ok || !init.Def || init.X != i || i.Defn != init || !recordDecl(init, i) ||
		init.Y == nil || len(init.Y.Init()) != 0 {
		return nil, indexInterval{}
	}
	start := bound(init.Y, -1)
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || start < 0 {
		return nil, indexInterval{}
	}
	cmp, operand := counterBound(test, true, i)
	if cmp == ir.OXXX {
		return nil, indexInterval{}
	}
	limit := counterLimit(operand, op)
	if limit == nil || !counterProgress(uint(i.Type().Size()*8), i.Type().IsSigned(), cmp, op, limit, step.Val()) {
		return nil, indexInterval{}
	}
	end, ok := constant.Int64Val(limit)
	if !ok || end < 0 || writesIndices(loop.Body, i, nil) || writesIndices(ir.Nodes{test}, i, nil) {
		return nil, indexInterval{}
	}
	lo, hi := start, end
	if op == ir.OSUB {
		lo, hi = end, start
	}
	if cmp == ir.OLT {
		hi--
	}
	if cmp == ir.OGT {
		if lo >= hi {
			return nil, indexInterval{}
		}
		lo++
	}
	if lo > hi {
		return nil, indexInterval{}
	}
	return i, interval(uint64(lo), uint64(hi))
}
