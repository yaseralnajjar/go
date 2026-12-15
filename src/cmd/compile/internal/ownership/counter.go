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

// countedLoop proves progress independently of the initial value. Every
// backedge, including continue, executes the post statement. A strictly
// monotone counter in a finite integer type must eventually exit.
// This proves no bounds on accesses within the loop.
func countedLoop(fn *ir.Func, loop *ir.ForStmt) bool {
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 || len(test.Y.Init()) != 0 || loop.Post == nil || len(loop.Post.Init()) != 0 {
		return false
	}
	i, ok := test.X.(*ir.Name)
	if !ok || i.Curfn != fn || i.Class != ir.PAUTO && i.Class != ir.PPARAM ||
		i.Addrtaken() || i.IsClosureVar() || !i.Type().IsInteger() || !types.Identical(i.Type(), test.Y.Type()) {
		return false
	}
	var op ir.Op
	var step ir.Node
	switch post := loop.Post.(type) {
	case *ir.AssignOpStmt:
		if post.X != i {
			return false
		}
		op, step = post.AsOp, post.Y
	case *ir.AssignStmt:
		add, ok := post.Y.(*ir.BinaryExpr)
		if !ok || post.X != i || add.X != i || len(add.Init()) != 0 {
			return false
		}
		op, step = add.Op(), add.Y
	default:
		return false
	}
	if len(step.Init()) != 0 || !ir.IsConst(step, constant.Int) || !types.Identical(i.Type(), step.Type()) {
		return false
	}
	var limit constant.Value
	switch {
	case ir.IsConst(test.Y, constant.Int):
		limit = test.Y.Val()
	case test.Y.Op() == ir.ONAME:
	case test.Y.Op() == ir.OLEN || test.Y.Op() == ir.OCAP:
		if test.Y.(*ir.UnaryExpr).X.Op() != ir.ONAME {
			return false
		}
	default:
		return false
	}
	return counterProgress(uint(i.Type().Size()*8), i.Type().IsSigned(), test.Op(), op, limit, step.Val()) && !writesIndices(loop.Body, i, nil)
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
