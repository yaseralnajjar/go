// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"internal/abi/ownershipabi"
)

func frameMain(fn *ir.Func) bool {
	return fn != nil && fn.Sym().Name == "main" && base.Ctxt.Pkgpath == "main" &&
		fn.Type().Recv() == nil && fn.Type().NumParams() == 0 && fn.Type().NumResults() == 0
}

func frameScheduler(fn *ir.Func) bool {
	return handoffWorker(fn) || frameMain(fn)
}

// A worker receives its handles as parameters. Main binds each handle
// once from a channel table slot. Recheck the lowered handle here, in
// addition to checking slot identity across launches in validChannels.
func frameHandle(v ir.Node) bool {
	return schedulerHandle(v) && frameElement(v.Type().Elem())
}

// Check the channel table and payload independently of the exchange
// protocol. Pointer transfers have a separate cleanup proof.
func schedulerHandle(v ir.Node) bool {
	conv, ok := v.(*ir.ConvExpr)
	if !ok || !conv.Type().IsChan() {
		return false
	}
	call, ok := conv.X.(*ir.CallExpr)
	if !ok || !frameOperation(call) || len(call.Args) != 4 || !call.Args[2].Type().IsUintptr() || len(call.Args[2].Init()) != 0 {
		return false
	}
	slot, count := bound(call.Args[0], -1), bound(call.Args[1], -1)
	return slot >= 0 && slot < count && count <= ownershipabi.MaxChannels &&
		sharedHandle(conv, int(slot), int(count)) == call && len(call.Args[3].Init()) == 0 && bound(call.Args[3], -1) == channelPayload(conv.Type().Elem())
}

func frameChannel(fn *ir.Func, handle ir.Node) *ir.Name {
	ch := schedulerChannel(fn, handle)
	if ch == nil || !frameElement(ch.Type().Elem()) {
		return nil
	}
	return ch
}

func schedulerChannel(fn *ir.Func, handle ir.Node) *ir.Name {
	conv, ok := handle.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVNOP || conv.Type() != types.Types[types.TUNSAFEPTR] || len(conv.Init()) != 0 {
		return nil
	}
	ch, ok := conv.X.(*ir.Name)
	if !ok || ch.Curfn != fn || !ch.Type().IsChan() {
		return nil
	}
	if ch.Class == ir.PAUTO && frameMain(fn) {
		as, ok := ch.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != ch || !schedulerHandle(as.Y) || !types.Identical(as.Y.Type(), ch.Type()) ||
			ch.Addrtaken() || ch.IsClosureVar() || ir.Reassigned(ch) {
			return nil
		}
		return ch
	}
	if ch.Class != ir.PPARAM || !slices.ContainsFunc(WorkerParams(fn), func(p *types.Field) bool { return p.Nname == ch && p.Type == ch.Type() }) {
		return nil
	}
	return ch
}

func frameDirection(fn *ir.Func, handle, sending ir.Node) bool {
	ch := frameChannel(fn, handle)
	return ch != nil && wordValue(ch.Type().Elem()) && frameSelectDirection(fn, handle, sending)
}

func frameSelectDirection(fn *ir.Func, handle, sending ir.Node) bool {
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

// On cancellation the goroutine must return immediately after dropping
// all live owners. fixedAudit.flow checks the identity and order of
// those drops on the return edge.
func frameExchange(fn *ir.Func, as *ir.AssignListStmt, next ir.Node) bool {
	if as.Op() != ir.OAS2FUNC || len(as.Rhs) != 1 || len(as.Init()) != 0 || !frameScheduler(fn) {
		return false
	}
	call, ok := as.Rhs[0].(*ir.CallExpr)
	if !ok || !frameOperation(call) {
		return false
	}
	args := call.Args
	name := borrowRuntimeCall(call)
	switch name {
	case "ownershipExchange", "ownershipWorkerExchange":
		if (name == "ownershipExchange") != frameMain(fn) {
			return false
		}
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
		if ch := frameChannel(fn, args[0]); ch == nil || !wordValue(ch.Type().Elem()) || !ch.Type().ChanDir().CanRecv() {
			return false
		}
	default:
		return false
	}
	return frameCancellation(fn, as.Lhs[1], next)
}

func frameCancellation(fn *ir.Func, cancelled, next ir.Node) bool {
	guard, ok := next.(*ir.IfStmt)
	if !ok || !exchangeTemp(fn, cancelled, types.TBOOL) || guard.Cond != cancelled {
		return false
	}
	return frameShutdown(guard)
}

func frameShutdown(guard *ir.IfStmt) bool {
	return frameStop(guard, nil)
}

// A helper must signal cancellation after releasing its own storage.
// Its caller will perform the next cleanup. No ordinary result may
// escape on this edge, including a partially computed named result.
func frameStop(guard *ir.IfStmt, helper *ir.Func) bool {
	if len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) == 0 {
		return false
	}
	// A collection has two cleanup operations. Check their shape here.
	// The frame and slice audits match the storage record to the owner
	// and check the exact release order on the cancellation edge.
	drops := guard.Body[:len(guard.Body)-1]
	for i, drop := range drops {
		if borrowRuntimeCall(drop) == "ownershipDropRows" {
			args := drop.(*ir.CallExpr).Args
			if len(args) != 2 || i+1 == len(drops) || sliceRelease(drops[i+1]) == nil {
				return false
			}
			rows, _ := args[0].(*ir.Name)
			if !elementRelease(drop, rows) {
				return false
			}
			continue
		}
		if releasedString(drop) == nil && sliceRelease(drop) == nil && borrowRuntimeCall(drop) != "ownershipFree" {
			return false
		}
	}
	ret, ok := guard.Body[len(guard.Body)-1].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 {
		return false
	}
	if helper != nil {
		return cancelReturn(helper, ret, true)
	}
	return len(ret.Results) == 0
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
	case "ownershipRunInits":
		// pkginit.MakeTask prepends the initializer runner after the
		// ownership pass. It must still precede every acquisition.
		fn := a.viewCaller
		return frameMain(fn) && parent == fn && a.statements[call] == fn &&
			len(fn.Body) != 0 && fn.Body[0] == call && plainRuntimeCall(call, name, 0)
	case "ownershipSignalLink":
		p, _ := signalLink(a.viewCaller, call)
		return p != nil
	case "ownershipTimerClaim", "ownershipTimerWait", "ownershipSignalDeadline", "ownershipSignalCause":
		return callbackChannel(a.viewCaller, call, name) != nil
	case "ownershipDeadline":
		return plainRuntimeCall(call, name, 1) && call.Args[0].Type() == types.Types[types.TINT64] && call.Type() == types.Types[types.TUINT64]
	case "ownershipDelay":
		return !handoffWorker(a.viewCaller) && plainRuntimeCall(call, name, 2) && timerWaitArgs(call)
	case "ownershipSharedChan":
		return frameMain(a.viewCaller) && frameHandle(parent)
	case "ownershipSpawn":
		return frameMain(a.viewCaller) && parent != nil && a.statements[call] == parent &&
			frameOperation(call) && len(call.Args) == 3 && scalarArguments(call, call.Fun.Type())
	case "ownershipChildLoop":
		return handoffWorker(a.viewCaller) && a.statements[call] == parent && parent != nil &&
			plainRuntimeCall(call, name, 2) && scalarArguments(call, call.Fun.Type())
	case "ownershipYield", "ownershipQuantum", "ownershipSleep", "ownershipCompute", "ownershipJoinChildren", "ownershipSpawnChild":
		guard, ok := parent.(*ir.IfStmt)
		if !ok || guard.Cond != call || a.statements[guard] == nil || !frameOperation(call) {
			return false
		}
		if !frameScheduler(a.viewCaller) {
			edge := cancelEdge{call: call, target: directTarget(call)}
			return typecheck.Target.OwnershipCancel[a.viewCaller] && edge.suspension() && frameStop(guard, a.viewCaller)
		}
		if !frameShutdown(guard) {
			return false
		}
		switch name {
		case "ownershipJoinChildren":
			if !handoffWorker(a.viewCaller) || len(call.Args) != 1 {
				return false
			}
			ch := frameChannel(a.viewCaller, call.Args[0])
			return ch != nil && ch.Type().Elem() == types.Types[types.TINT] && ch.Type().ChanDir().CanSend()
		case "ownershipCompute":
			return handoffWorker(a.viewCaller) && len(call.Args) == 0
		case "ownershipSpawnChild":
			if !handoffWorker(a.viewCaller) || len(call.Args) != 7 || call.Fun.Type().NumParams() != 7 {
				return false
			}
			for i, arg := range call.Args[:6] {
				t := call.Fun.Type().Param(i).Type
				if !scalar(t) || !types.Identical(t, arg.Type()) {
					return false
				}
			}
			tail, ok := childTail(call.Args[6])
			count := bound(call.Args[2], -1)
			return ok && count >= 0 && integerLiteral(call.Args[2], count) &&
				types.Identical(call.Args[6].Type(), call.Fun.Type().Param(6).Type) &&
				max(int64(0), count-2) == int64(len(tail))
		default:
			return (cancelEdge{call: call, target: directTarget(call)}).suspension()
		}
	case "ownershipExchange", "ownershipWorkerExchange", "ownershipReceive", "ownershipAwait":
		if a.exchange == nil || a.exchange != parent || a.exchange.Rhs[0] != call {
			return false
		}
		a.exchange = nil
		return true
	case "ownershipRegister":
		// Only the contiguous list checked with its dispatch can
		// register. The await consumes this permission.
		return a.exchange != nil && parent != nil && a.statements[a.exchange] == parent && a.statements[call] == parent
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
