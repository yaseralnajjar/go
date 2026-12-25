// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"go/constant"
)

// A parked select commits a move before its frame resumes. Independently
// compare each pointer registration and the first operation of its arm
// with the original communication. The resumed arm must put the payload
// in the right cleanup slot even if its only continuation is cancellation.
func (c *checker) auditSelect(sel *ir.SelectStmt, register ir.Nodes, sw *ir.SwitchStmt) {
	if len(sel.Cases) != len(register) || len(sw.Cases) != len(register) {
		reject(sel, "inconsistent number of registered select operations")
		return
	}
	for i, cc := range sel.Cases {
		timer := c.timers.selected(cc)
		if timer.gate != nil {
			if signalRegistration(c.fn, register[i], i) != timer.gate {
				reject(cc, "cannot verify borrowed cancellation signal")
			}
			continue
		}
		if selectTimer(cc) != nil || timer.slot != nil {
			if !deadlineRegistration(c.fn, register[i], i) {
				reject(cc, "cannot verify select deadline")
			}
			continue
		}
		var channel ir.Node
		var owner, status *ir.Name
		var target *ir.IndexExpr
		send, sending := cc.Comm.(*ir.SendStmt)
		if _, slice := cc.Comm.(*ir.AssignStmt); slice {
			continue // frame audit pairs the registration with its lowered receive
		}
		if sending {
			channel = send.Chan
			owner, _ = send.Value.(*ir.Name)
		} else {
			as := cc.Comm.(*ir.AssignListStmt)
			channel = as.Rhs[0].(*ir.UnaryExpr).X
			owner, _ = as.Lhs[0].(*ir.Name)
			target, _ = as.Lhs[0].(*ir.IndexExpr)
			if !ir.IsBlank(as.Lhs[1]) {
				status, _ = as.Lhs[1].(*ir.Name)
			}
		}
		if !channel.Type().Elem().IsPtr() {
			continue
		}
		arm := sw.Cases[i]
		body := arm.Body
		if target != nil {
			owner, body = selectedStore(body, target)
		}
		discard := !sending && owner != nil && ir.IsBlank(owner) && len(body) > 0
		if discard {
			owner = discardedPointer(body[0], channel, false, status)
		}
		if owner == nil || !types.Identical(channel.Type().Elem(), owner.Type()) ||
			i == len(register)-1 && len(arm.List) != 0 ||
			i != len(register)-1 && (len(arm.List) != 1 || bound(arm.List[0], -1) != int64(i)) ||
			!registeredPointer(register[i], channel, owner, i, sending) ||
			!discard && !selectedPointer(body, channel, owner, c.dropSlot(owner), status, sending) {
			reject(cc, "unverified pointer transfer in select")
		}
	}
}

// An indexed receive first owns the message in a private slot. The
// slice verifier checks the bounds and the final store. Check that this
// arm delivers to the same slot and the requested destination.
func selectedStore(body ir.Nodes, idx *ir.IndexExpr) (*ir.Name, ir.Nodes) {
	if len(body) == 0 {
		return nil, nil
	}
	block, ok := body[0].(*ir.BlockStmt)
	if !ok || len(block.Init()) != 0 || len(block.List) < 2 || len(block.List) > 3 {
		return nil, nil
	}
	transfer, ok := block.List[len(block.List)-1].(*ir.BlockStmt)
	if !ok || len(transfer.List) != 2 || borrowRuntimeCall(transfer.List[0]) != "ownershipReplacePointer" {
		return nil, nil
	}
	args := transfer.List[0].(*ir.CallExpr).Args
	if len(args) != 4 || args[0] != idx.X {
		return nil, nil
	}
	if !sameReceiveIndex(args[1], idx.Index) {
		return nil, nil
	}
	slot, ok := args[2].(*ir.Name)
	if !ok || !slot.AutoTemp() || !clearedPointer(transfer.List[1], slot) {
		return nil, nil
	}
	if len(block.List) == 3 {
		guard, ok := block.List[1].(*ir.IfStmt)
		if !ok || !validReceiveBounds(guard, idx.X, idx.Index, slot) {
			return nil, nil
		}
	}
	return slot, block.List
}

func selectAddress(n, x ir.Node) bool {
	conv, ok := n.(*ir.ConvExpr)
	return ok && conv.Op() == ir.OCONVNOP && conv.X == x && len(conv.Init()) == 0 && conv.Type().IsUnsafePtr()
}

func registeredPointer(n, channel ir.Node, owner *ir.Name, index int, sending bool) bool {
	if borrowRuntimeCall(n) != "ownershipRegister" || len(n.Init()) != 0 {
		return false
	}
	args := n.(*ir.CallExpr).Args
	return len(args) == 5 && selectAddress(args[0], channel) && bound(args[1], -1) == int64(index) &&
		ir.IsConst(args[2], constant.Bool) && ir.BoolVal(args[2]) == sending && bound(args[3], -1) == 0 &&
		(sending && selectAddress(args[4], owner) || !sending && plainNil(args[4]))
}

func selectedPointer(body ir.Nodes, channel ir.Node, owner, slot, status *ir.Name, sending bool) bool {
	if len(body) == 0 {
		return false
	}
	b, ok := body[0].(*ir.BlockStmt)
	if !ok || len(b.Init()) != 0 {
		return false
	}
	list := b.List
	for len(list) != 0 && list[0].Op() == ir.ODCL {
		if len(list[0].Init()) != 0 {
			return false
		}
		list = list[1:]
	}
	if len(list) < 2 {
		return false
	}
	as, ok := list[0].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2FUNC || len(as.Init()) != 0 || len(as.Lhs) != 2 || as.Lhs[0] != slot || len(as.Rhs) != 1 {
		return false
	}
	call, ok := as.Rhs[0].(*ir.CallExpr)
	if !ok || len(call.Init()) != 0 || len(call.Args) == 0 || !selectAddress(call.Args[0], channel) {
		return false
	}
	if status == nil {
		if !borrowExchange(call, owner) || ir.BoolVal(call.Args[2]) != sending {
			return false
		}
	} else {
		// Only a guarded pair can take a closed receive. Its status
		// must describe the same slot the cancellation edge drops.
		if sending || owner != slot || borrowRuntimeCall(call) != "ownershipDrainPointer" || len(call.Args) != 1 || len(list) != 3 {
			return false
		}
		if !validReceiveStatus(list[2], slot, status, true) {
			return false
		}
	}
	stop, ok := list[1].(*ir.IfStmt)
	if !ok || len(stop.Init()) != 0 || stop.Cond != as.Lhs[1] || len(stop.Else) != 0 || len(stop.Body) < 2 || stop.Body[len(stop.Body)-1].Op() != ir.ORETURN {
		return false
	}
	return singleGuardedDrop(stop.Body, slot)
}

func validReceiveStatus(n ir.Node, slot, status *ir.Name, declared bool) bool {
	ready, ok := n.(*ir.AssignStmt)
	if !ok || ready.Op() != ir.OAS || ready.Def != declared || len(ready.Init()) != 0 || ready.X != status || declared != (status.Defn == ready) {
		return false
	}
	test, ok := ready.Y.(*ir.BinaryExpr)
	return ok && test.Op() == ir.ONE && test.X == slot && plainNil(test.Y) && len(test.Init()) == 0
}

func singleGuardedDrop(body ir.Nodes, slot *ir.Name) bool {
	drops := 0
	for _, stmt := range body {
		if !ir.Any(stmt, func(n ir.Node) bool { return n == slot }) {
			continue
		}
		if !guardedDrop(stmt, slot) {
			return false
		}
		drops++
	}
	return drops == 1
}

func guardedDrop(stmt ir.Node, slot *ir.Name) bool {
	guard, ok := stmt.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 {
		return false
	}
	test, ok := guard.Cond.(*ir.BinaryExpr)
	return ok && test.X == slot && len(test.Init()) == 0 && test.Op() == ir.ONE && plainNil(test.Y) &&
		len(guard.Body) == 1 && staticFree(guard.Body[0], slot, slot.Type().Elem().Size())
}

// A deadline has no channel handle, transfer direction or borrowed
// payload. Only a saved scalar may survive across the registration.
func deadlineRegistration(fn *ir.Func, n ir.Node, index int) bool {
	call, ok := n.(*ir.CallExpr)
	if !ok || !plainRuntimeCall(call, "ownershipRegister", 5) {
		return false
	}
	a := call.Args
	return plainNil(a[0]) && integerLiteral(a[1], int64(index)) && ir.IsConst(a[2], constant.Bool) &&
		!ir.BoolVal(a[2]) && exchangeTemp(fn, a[3], types.TUINT64) && plainNil(a[4])
}

// A derived signal can receive only a close notification. It carries
// no payload and the copied tick belongs to the waiting frame.
func signalRegistration(fn *ir.Func, n ir.Node, index int) *ir.Name {
	call, ok := n.(*ir.CallExpr)
	if !ok || !plainRuntimeCall(call, "ownershipRegister", 5) {
		return nil
	}
	a := call.Args
	if !integerLiteral(a[1], int64(index)) || !ir.IsConst(a[2], constant.Bool) || ir.BoolVal(a[2]) || !exchangeTemp(fn, a[3], types.TUINT64) || !plainNil(a[4]) {
		return nil
	}
	ch := schedulerChannel(fn, a[0])
	if ch == nil || !EmptyStruct(ch.Type().Elem()) || ch.Type().ChanDir() != types.Cboth {
		return nil
	}
	return ch
}
