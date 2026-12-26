// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// An ignored pointer is still a transfer. On a shared channel the
// receiver can wake after delivery, on close, or just for cancellation.
// Keep a drop slot until the exchange has chosen a continuation. No
// user statement can observe the value, so retire it before the body.
func (c *checker) discardPointer(at, channel ir.Node) ir.Node {
	pos := at.Pos()
	_, drain := at.(*ir.RangeStmt)
	typ := channel.Type().Elem()
	slot := typecheck.TempAt(pos, c.fn, typ)
	handle := typecheck.ConvNop(channel, types.Types[types.TUNSAFEPTR])
	call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipDrainPointer", typ.Elem()), ir.Nodes{handle}, false)
	c.guardDrop(slot)
	c.heap = append(c.heap, slot)
	body := c.checkedExchange(pos, slot, call)
	c.heap = c.heap[:len(c.heap)-1]
	var status *ir.Name
	if pair, ok := at.(*ir.AssignListStmt); ok && !ir.IsBlank(pair.Lhs[1]) {
		status = pair.Lhs[1].(*ir.Name)
		c.write(status)
		body = append(ir.TakeInit(pair), body...)
		body.Append(receiveStatus(pair, slot, status))
	}
	if drain {
		empty := ir.NewBinaryExpr(pos, ir.OEQ, slot, ir.NewNilExpr(pos, typ))
		body.Append(ir.NewIfStmt(pos, empty, ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}, nil))
	}
	body.Append(dropPointer(pos, slot, true))
	block := typecheck.Stmt(ir.NewBlockStmt(pos, body))
	if discardedPointer(block, channel, drain, status) != slot {
		reject(channel, "cannot verify cleanup of discarded receive")
	}
	return block
}

// Reconstruct the slot independently of the checker. Cancellation and
// normal delivery must each drop the same slot once. Only a closed drain
// can break out of the loop, and only when no pointer was delivered.
func discardedPointer(n, channel ir.Node, drain bool, status *ir.Name) *ir.Name {
	b, ok := n.(*ir.BlockStmt)
	if !ok || len(b.Init()) != 0 || drain && status != nil {
		return nil
	}
	list := b.List
	declared := false
	if status != nil && len(list) > 0 {
		if decl, ok := list[0].(*ir.Decl); ok {
			if decl.X != status || len(decl.Init()) != 0 {
				return nil
			}
			list = list[1:]
			declared = true
		}
	}
	want := 3
	if drain || status != nil {
		want++
	}
	if len(list) != want {
		return nil
	}
	as, ok := list[0].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2FUNC || len(as.Init()) != 0 || len(as.Lhs) != 2 || len(as.Rhs) != 1 {
		return nil
	}
	slot, ok := as.Lhs[0].(*ir.Name)
	if !ok || !slot.AutoTemp() || slot.Addrtaken() || !types.Identical(slot.Type(), channel.Type().Elem()) {
		return nil
	}
	cancelled, ok := as.Lhs[1].(*ir.Name)
	if !ok || !cancelled.AutoTemp() || cancelled.Addrtaken() || cancelled.Curfn != slot.Curfn || cancelled.Type() != types.Types[types.TBOOL] {
		return nil
	}
	call, ok := as.Rhs[0].(*ir.CallExpr)
	if !ok || borrowRuntimeCall(call) != "ownershipDrainPointer" || call.GoDefer || len(call.KeepAlive) != 0 || len(call.Init()) != 0 || len(call.Args) != 1 || !selectAddress(call.Args[0], channel) {
		return nil
	}
	stop, ok := list[1].(*ir.IfStmt)
	if !ok || stop.Cond != cancelled || !exitsOnTrue(stop) || !singleGuardedDrop(stop.Body, slot) {
		return nil
	}
	if status != nil && !validReceiveStatus(list[2], slot, status, declared) {
		return nil
	}
	if drain {
		empty, ok := list[2].(*ir.IfStmt)
		if !ok || len(empty.Init()) != 0 || len(empty.Else) != 0 || len(empty.Body) != 1 {
			return nil
		}
		test, ok := empty.Cond.(*ir.BinaryExpr)
		if !ok || test.Op() != ir.OEQ || test.X != slot || !plainNil(test.Y) || len(test.Init()) != 0 {
			return nil
		}
		br, ok := empty.Body[0].(*ir.BranchStmt)
		if !ok || br.Op() != ir.OBREAK || br.Label != nil || len(br.Init()) != 0 {
			return nil
		}
	}
	if !guardedDrop(list[len(list)-1], slot) {
		return nil
	}
	return slot
}
