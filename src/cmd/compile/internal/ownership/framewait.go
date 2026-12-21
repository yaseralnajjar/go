// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"internal/abi/ownershipabi"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A blocked select parks once for the whole list. Every registration
// must be contiguous, refer to a word channel and carry a nil pointer.
// The await is the only suspension point before the selected exchange.
func frameWait(fn *ir.Func, parent ir.Node, list ir.Nodes) *ir.AssignListStmt {
	branch, ok := parent.(*ir.IfStmt)
	count := len(list) - 2
	if !ok || count < 2 || count > ownershipabi.MaxSelectCases || !slices.Equal(branch.Body, list) ||
		!frameScheduler(fn) {
		return nil
	}
	for i, n := range list[:count] {
		if borrowRuntimeCall(n) != "ownershipRegister" {
			return nil
		}
		call := n.(*ir.CallExpr)
		args := call.Args
		if !frameOperation(call) || len(args) != 5 || !frameDirection(fn, args[0], args[2]) || bound(args[1], -1) != int64(i) ||
			args[3].Type() != types.Types[types.TUINT64] || !ir.BoolVal(args[2]) && !integerLiteral(args[3], 0) ||
			!ir.IsNil(args[4]) || args[4].Type() != types.Types[types.TUNSAFEPTR] {
			return nil
		}
	}
	as, ok := list[count].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2FUNC || len(as.Init()) != 0 || len(as.Lhs) != 2 || len(as.Rhs) != 1 ||
		!exchangeTemp(fn, as.Lhs[0], types.TINT) || borrowRuntimeCall(as.Rhs[0]) != "ownershipAwait" ||
		!frameCancellation(fn, as.Lhs[1], list[count+1]) {
		return nil
	}
	call := as.Rhs[0].(*ir.CallExpr)
	if !frameOperation(call) || len(call.Args) != 0 {
		return nil
	}
	// Both paths must write the same case number. Only a zero
	// readiness mask permits publishing the pending offers.
	cond, ok := branch.Cond.(*ir.BinaryExpr)
	if !ok || len(branch.Init()) != 0 || len(branch.Else) != 1 || cond.Op() != ir.OEQ ||
		len(cond.Init()) != 0 || !integerLiteral(cond.Y, 0) {
		return nil
	}
	pick, ok := branch.Else[0].(*ir.AssignStmt)
	if !ok || pick.X != as.Lhs[0] || len(pick.Init()) != 0 || borrowRuntimeCall(pick.Y) != "ownershipChoose" {
		return nil
	}
	choose := pick.Y.(*ir.CallExpr)
	if !frameProbe(fn, choose, "ownershipChoose", pick) || choose.Args[0] != cond.X {
		return nil
	}
	return as
}

// Readiness, selection among already-ready cases and close do not
// publish user pointers. Check their handles and word operands too.
func frameProbe(fn *ir.Func, call *ir.CallExpr, name string, parent ir.Node) bool {
	if !frameScheduler(fn) || !frameOperation(call) {
		return false
	}
	args := call.Args
	if name == "ownershipChoose" {
		as, ok := parent.(*ir.AssignStmt)
		return ok && as.Y == call && exchangeTemp(fn, as.X, types.TINT) && len(args) == 1 && exchangeTemp(fn, args[0], types.TUINT64)
	}
	if len(args) != 2 || !ir.IsConst(args[1], constant.Bool) {
		return false
	}
	if name == "ownershipChanReady" {
		return frameDirection(fn, args[0], args[1])
	}
	ch := frameChannel(fn, args[0])
	return ch != nil && (name == "ownershipChanInfo" || name == "ownershipClose" && ir.BoolVal(args[1]) == fixedSlice(ch.Type().Elem()) && ch.Type().ChanDir().CanSend())
}
