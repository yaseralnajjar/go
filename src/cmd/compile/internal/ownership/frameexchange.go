// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A checked word call cannot retain a worker's frame or carry
// an address across the exchange. Only declared channel parameters
// identify a mailbox. The requested direction must be authorized.
func frameChannel(fn *ir.Func, handle ir.Node) *ir.Name {
	conv, ok := handle.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVNOP || conv.Type() != types.Types[types.TUNSAFEPTR] || len(conv.Init()) != 0 {
		return nil
	}
	ch, ok := conv.X.(*ir.Name)
	if !ok || ch.Class != ir.PPARAM || ch.Curfn != fn || !ch.Type().IsChan() || !wordValue(ch.Type().Elem()) ||
		!slices.ContainsFunc(WorkerParams(fn), func(p *types.Field) bool { return p.Nname == ch && p.Type == ch.Type() }) {
		return nil
	}
	return ch
}

func frameDirection(fn *ir.Func, handle, sending ir.Node) bool {
	ch := frameChannel(fn, handle)
	if ch == nil || !ir.IsConst(sending, constant.Bool) {
		return false
	}
	dir := ch.Type().ChanDir()
	if ir.BoolVal(sending) {
		return dir.CanSend()
	}
	return dir.CanRecv()
}

func frameOperation(call *ir.CallExpr) bool {
	return !call.GoDefer && !call.IsDDD && len(call.Init()) == 0 && call.DeferAt == nil && call.RType == nil && len(call.KeepAlive) == 0
}

// On cancellation the worker must return immediately after dropping
// all live owners. fixedAudit.flow checks the identity and order of
// those drops on the return edge.
func frameExchange(fn *ir.Func, as *ir.AssignListStmt, next ir.Node) bool {
	if as.Op() != ir.OAS2FUNC || len(as.Rhs) != 1 || len(as.Init()) != 0 || !handoffWorker(fn) {
		return false
	}
	call, ok := as.Rhs[0].(*ir.CallExpr)
	if !ok || !frameOperation(call) {
		return false
	}
	args := call.Args
	switch borrowRuntimeCall(call) {
	case "ownershipWorkerExchange":
		if len(as.Lhs) != 2 || len(args) != 3 || !frameDirection(fn, args[0], args[2]) || args[1].Type() != types.Types[types.TUINT64] {
			return false
		}
		if ir.BoolVal(args[2]) {
			if !ir.IsBlank(as.Lhs[0]) {
				return false
			}
		} else if !integerLiteral(args[1], 0) || !ir.IsBlank(as.Lhs[0]) && !exchangeTemp(fn, as.Lhs[0], types.TUINT64) {
			return false
		}
	case "ownershipReceive":
		if len(args) != 1 || len(as.Lhs) != 3 || !exchangeTemp(fn, as.Lhs[0], types.TUINT64) ||
			!exchangeTemp(fn, as.Lhs[2], types.TBOOL) || as.Lhs[1] == as.Lhs[2] {
			return false
		}
		if ch := frameChannel(fn, args[0]); ch == nil || !ch.Type().ChanDir().CanRecv() {
			return false
		}
	default:
		return false
	}
	return frameCancellation(fn, as.Lhs[1], next)
}

func frameCancellation(fn *ir.Func, cancelled, next ir.Node) bool {
	guard, ok := next.(*ir.IfStmt)
	if !ok || !exchangeTemp(fn, cancelled, types.TBOOL) || guard.Cond != cancelled || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) == 0 {
		return false
	}
	for _, drop := range guard.Body[:len(guard.Body)-1] {
		if releasedString(drop) == nil && sliceRelease(drop) == nil && borrowRuntimeCall(drop) != "ownershipFree" {
			return false
		}
	}
	ret, ok := guard.Body[len(guard.Body)-1].(*ir.ReturnStmt)
	return ok && len(ret.Init()) == 0 && len(ret.Results) == 0
}

func exchangeTemp(fn *ir.Func, v ir.Node, kind types.Kind) bool {
	x, ok := v.(*ir.Name)
	return ok && x.Class == ir.PAUTO && x.Curfn == fn && x.AutoTemp() && !x.Addrtaken() && x.Type() == types.Types[kind]
}

// Check channel operations and the pure bit conversions used by
// PackScalar and UnpackScalar independently of ordinary calls.
// The caller visits every operand, including packing initializers.
func (a *fixedAudit) frameWordCall(call *ir.CallExpr, name string, parent ir.Node) bool {
	switch name {
	case "ownershipWorkerExchange", "ownershipReceive", "ownershipAwait":
		if a.exchange == nil || a.exchange != parent || a.exchange.Rhs[0] != call {
			return false
		}
		a.exchange = nil
		return true
	case "ownershipRegister":
		// children checks the whole registration list before the
		// first call. Registration inside an operand cannot qualify.
		return a.statements[call] == parent && parent != nil
	case "ownershipChanReady", "ownershipChanInfo", "ownershipClose", "ownershipChoose":
		return frameProbe(a.viewCaller, call, name, parent)
	}
	var in, out types.Kind
	switch name {
	case "ownershipFloat32Bits":
		in, out = types.TFLOAT32, types.TUINT64
	case "ownershipFloat64Bits":
		in, out = types.TFLOAT64, types.TUINT64
	case "ownershipFloat32Value":
		in, out = types.TUINT64, types.TFLOAT32
	case "ownershipFloat64Value":
		in, out = types.TUINT64, types.TFLOAT64
	default:
		return false
	}
	return len(call.Args) == 1 && frameOperation(call) &&
		call.Args[0].Type() == types.Types[in] && call.Type() == types.Types[out]
}
