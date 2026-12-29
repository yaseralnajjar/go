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
// must be contiguous. Only a slice send can publish a descriptor.
// The await is the only suspension point before the selected exchange.
func frameWait(fn *ir.Func, parent ir.Node, list ir.Nodes) *ir.AssignListStmt {
	branch, ok := parent.(*ir.IfStmt)
	count := len(list) - 2
	if !ok || count < 1 || count > ownershipabi.MaxSelectCases || !slices.Equal(branch.Body, list) ||
		!frameScheduler(fn) {
		return nil
	}
	for i, n := range list[:count] {
		if borrowRuntimeCall(n) != "ownershipRegister" {
			return nil
		}
		call := n.(*ir.CallExpr)
		args := call.Args
		if !frameOperation(call) || len(args) != 5 || bound(args[1], -1) != int64(i) {
			return nil
		}
		if signalRegistration(fn, call, i) != nil {
			continue
		}
		if count == 1 {
			return nil
		}
		if ir.IsNil(args[0]) {
			if !deadlineRegistration(fn, call, i) {
				return nil
			}
			continue
		}
		if !frameSelectDirection(fn, args[0], args[2]) || args[3].Type() != types.Types[types.TUINT64] ||
			args[4].Type() != types.Types[types.TUNSAFEPTR] {
			return nil
		}
		ch := frameChannel(fn, args[0])
		// Only a payload-bearing send may carry a data word. A
		// deadline cannot be reinterpreted as a send on its gate.
		if (!ir.BoolVal(args[2]) || EmptyStruct(ch.Type().Elem())) && !integerLiteral(args[3], 0) {
			return nil
		}
		if fixedSlice(ch.Type().Elem()) && ir.BoolVal(args[2]) {
			if borrowRuntimeCall(args[4]) != "ownershipOfferSlice" || !integerLiteral(args[3], 0) {
				return nil
			}
		} else if !ir.IsNil(args[4]) {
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
		return frameSelectDirection(fn, args[0], args[1])
	}
	ch := frameChannel(fn, args[0])
	return ch != nil && (name == "ownershipChanInfo" || name == "ownershipClose" && ir.BoolVal(args[1]) == fixedSlice(ch.Type().Elem()) && ch.Type().ChanDir().CanSend())
}

// The winner can have transferred storage while this frame was parked.
// Verify the first operation, channel and offered owner of each arm
// before permitting any user code or cleanup on the resumed path.
func (a *fixedAudit) frameSelection(registrations ir.Nodes, tag ir.Node, rest ir.Nodes) bool {
	if len(rest) == 0 {
		return false
	}
	sw, ok := rest[0].(*ir.SwitchStmt)
	if !ok || sw.Tag != tag || len(sw.Init()) != 0 || len(sw.Compiled) != 0 || len(sw.Cases) != len(registrations) {
		return false
	}
	for i, op := range registrations {
		// Check even word cases. An earlier duplicate label could
		// otherwise bypass a selected transfer.
		arm := sw.Cases[i]
		last := i == len(registrations)-1
		if arm.Var != nil || len(arm.Init()) != 0 || len(arm.RTypes) != 0 || last && len(arm.List) != 0 ||
			!last && (len(arm.List) != 1 || !integerLiteral(arm.List[0], int64(i))) {
			return false
		}
		reg := op.(*ir.CallExpr)
		if ir.IsNil(reg.Args[0]) {
			continue // verified deadline registration, no transfer
		}
		ch := frameChannel(a.viewCaller, reg.Args[0])
		if !fixedSlice(ch.Type().Elem()) {
			continue
		}
		if len(arm.Body) == 0 {
			return false
		}
		if ir.BoolVal(reg.Args[2]) {
			guard, ok := arm.Body[0].(*ir.IfStmt)
			if !ok || len(guard.Init()) != 0 || borrowRuntimeCall(guard.Cond) != "ownershipSendSlice" {
				return false
			}
			send := guard.Cond.(*ir.CallExpr)
			offer := reg.Args[4].(*ir.CallExpr)
			if len(send.Args) != 4 || len(offer.Args) != 4 || send.Args[1] != offer.Args[1] || !selectAddress(send.Args[0], ch) {
				return false
			}
		} else {
			as, ok := arm.Body[0].(*ir.AssignStmt)
			if !ok || borrowRuntimeCall(as.Y) != "ownershipReceiveSlice" {
				return false
			}
			dst, ok := as.X.(*ir.Name)
			// The declaration and the verified storage reset are
			// the only operations allowed before a matched receive.
			if !ok || len(as.Init()) != 2 || as.Init()[1] != a.records[a.storage[dst]] {
				return false
			}
			decl, ok := as.Init()[0].(*ir.Decl)
			if !ok || decl.X != dst || len(decl.Init()) != 0 {
				return false
			}
			recv := as.Y.(*ir.CallExpr)
			if len(recv.Args) != 5 || !selectAddress(recv.Args[0], ch) {
				return false
			}
		}
	}
	return true
}
