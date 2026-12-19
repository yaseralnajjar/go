// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"go/constant"
)

// checkDeferred admits failure signals only within a straight-line group
// ending in a recovery guard or a failure return. A later call may set the pending bit.
// Only a verified recovery can clear it during replay.
// Leave unrecognized uses for verify to diagnose at the call site.
func (signals unwindPlan) checkDeferred(block *ir.BlockStmt, forward *ir.Func, recovery map[*ir.Func]bool, checked map[*ir.LogicalExpr]bool) bool {
	list := block.List
	if len(list) < 3 || len(block.Init()) != 0 {
		return false
	}
	pending := pendingInit(list[0])
	if pending == nil {
		return false
	}
	last := list[len(list)-1]
	if forward != nil {
		if !ir.BoolVal(list[0].(*ir.AssignStmt).Y) || !signals.failureReturn(last, pending, forward) {
			return false
		}
	} else if !recoveryCall(last, pending, recovery) {
		return false
	}
	var updates []*ir.LogicalExpr
	for _, stmt := range list[1 : len(list)-1] {
		if branch, ok := stmt.(*ir.IfStmt); ok {
			active, ok := branch.Cond.(*ir.Name)
			if !ok || !active.AutoTemp() || active == pending || active.Addrtaken() || active.Type() != pending.Type() || len(branch.Init()) != 0 || len(branch.Else) != 0 {
				return false
			}
			switch len(branch.Body) {
			case 1:
				stmt = branch.Body[0]
			case 2:
				// A skipped registration must leave pending unchanged.
				clear := branch.Body[1]
				if !recoveryCall(branch.Body[0], pending, recovery) || pendingInit(clear) != pending || ir.BoolVal(clear.(*ir.AssignStmt).Y) {
					return false
				}
				continue
			default:
				return false
			}
		}
		if recovery[directTarget(stmt)] {
			return false
		}
		update, ok := signals.deferredUpdate(stmt, pending)
		if !ok {
			return false
		}
		if update == nil {
			continue
		}
		updates = append(updates, update)
	}
	for _, update := range updates {
		checked[update] = true
	}
	return true
}

// A failed helper returns zero values followed by the set failure bit.
// Cleanup can release its own storage but cannot read or change pending.
func (signals unwindPlan) failureReturn(stmt ir.Node, pending *ir.Name, fn *ir.Func) bool {
	if signals[fn] == nil || signals.owner(fn) || pending.Curfn != fn {
		return false
	}
	guard, ok := stmt.(*ir.IfStmt)
	if !ok || guard.Cond != pending || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) == 0 {
		return false
	}
	end := len(guard.Body) - 1
	for _, release := range guard.Body[:end] {
		if ir.Any(release, func(n ir.Node) bool {
			return n == pending || n.Op() == ir.ORETURN || n.Op() == ir.OGOTO
		}) {
			return false
		}
	}
	ret, ok := guard.Body[end].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) == 0 || len(ret.Results) != fn.Type().NumResults() {
		return false
	}
	for i, v := range ret.Results {
		if len(v.Init()) != 0 || !types.Identical(v.Type(), fn.Type().Result(i).Type) {
			return false
		}
		if i == len(ret.Results)-1 {
			return ir.IsConst(v, constant.Bool) && ir.BoolVal(v)
		}
		if !ir.IsZero(v) {
			return false
		}
	}
	return false
}

func recoveryCall(last ir.Node, pending *ir.Name, recovery map[*ir.Func]bool) bool {
	uses := func(n ir.Node) bool { return n == pending }
	// A panic-only handler is guarded by pending. A handler that can
	// observe normal return receives pending as its first argument.
	guard, guarded := last.(*ir.IfStmt)
	if guarded {
		if len(guard.Init()) != 0 || guard.Cond != pending || len(guard.Else) != 0 || len(guard.Body) != 1 {
			return false
		}
		last = guard.Body[0]
	}
	handler := directTarget(last)
	if handler == nil || !recovery[handler] || recoveryStatus(handler) == guarded {
		return false
	}
	call := last.(*ir.CallExpr)
	if call.Fun != handler.Nname || call.GoDefer || call.IsDDD || call.DeferAt != nil || call.RType != nil ||
		len(call.Init()) != 0 || len(call.KeepAlive) != 0 || len(call.Args) != handler.Type().NumParams() {
		return false
	}
	args := call.Args
	if !guarded {
		if args[0] != pending {
			return false
		}
		args = args[1:]
	}
	for _, arg := range args {
		if ir.Any(arg, uses) {
			return false
		}
	}
	return true
}

func pendingInit(stmt ir.Node) *ir.Name {
	init, ok := stmt.(*ir.AssignStmt)
	if !ok || len(init.Init()) != 0 || init.Y == nil || !ir.IsConst(init.Y, constant.Bool) || len(init.Y.Init()) != 0 {
		return nil
	}
	pending, ok := init.X.(*ir.Name)
	if !ok || !pending.AutoTemp() || pending.Addrtaken() || pending.Type() != types.Types[types.TBOOL] {
		return nil
	}
	return pending
}

// A drain always runs to completion. Check its complete control flow
// before accepting any signal: initialize once, clear each registration
// before replay, then forward the accumulated result to the caller.
func (signals unwindPlan) checkDrain(fn *ir.Func, source *ir.RangeStmt, checked map[*ir.LogicalExpr]bool) bool {
	if len(fn.Body) != 3 {
		return false
	}
	pending := pendingInit(fn.Body[0])
	if pending == nil || pending.Curfn != fn || ir.BoolVal(fn.Body[0].(*ir.AssignStmt).Y) {
		return false
	}
	ret, ok := fn.Body[2].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 || ret.Results[0] != pending {
		return false
	}
	loop, ok := fn.Body[1].(*ir.RangeStmt)
	if !ok || len(loop.Init()) != 0 || loop.Value != nil || len(loop.Body) < 2 || len(loop.X.Init()) != 0 {
		return false
	}
	trips := bound(loop.X, -1)
	if trips < 1 || trips != deferTrips(source) || trips > maxDeferTrips || len(fn.Dcl) == 0 {
		return false
	}
	key, ok := loop.Key.(*ir.Name)
	if !ok || !key.AutoTemp() || key.Curfn != fn || key.Type().Kind() != types.TINT {
		return false
	}
	uses := func(n ir.Node) bool { return n == pending || len(n.Init()) != 0 }
	step, ok := loop.Body[0].(*ir.AssignStmt)
	if !ok || ir.Any(step, uses) {
		return false
	}
	index, ok := step.X.(*ir.Name)
	if !ok || index == key || !index.AutoTemp() || index.Curfn != fn || index.Type().Kind() != types.TINT {
		return false
	}
	reverse, ok := step.Y.(*ir.BinaryExpr)
	if !ok || reverse.Op() != ir.OSUB || reverse.Y != key || bound(reverse.X, -1) != trips-1 {
		return false
	}
	var updates []*ir.LogicalExpr
	seen := make(map[*types.Field]bool)
	for _, stmt := range loop.Body[1:] {
		arm, ok := stmt.(*ir.IfStmt)
		if !ok || len(arm.Init()) != 0 || len(arm.Else) != 0 || len(arm.Body) != 2 || ir.Any(arm.Cond, uses) {
			return false
		}
		clear, ok := arm.Body[0].(*ir.AssignOpStmt)
		if !ok || clear.AsOp != ir.OANDNOT || ir.Any(clear, uses) {
			return false
		}
		field := clearedRegistration(arm.Cond, clear, fn.Dcl[0], index, deferMaskType(trips))
		if field == nil || seen[field] {
			return false
		}
		seen[field] = true
		update, ok := signals.deferredUpdate(arm.Body[1], pending)
		if !ok {
			return false
		}
		if update != nil {
			updates = append(updates, update)
		}
	}
	for _, update := range updates {
		checked[update] = true
	}
	return len(updates) != 0
}

// deferredUpdate accepts an ordinary call or an update of the form
// pending = call() || pending. Reversing the operands can skip calls.
func (signals unwindPlan) deferredUpdate(stmt ir.Node, pending *ir.Name) (*ir.LogicalExpr, bool) {
	if len(stmt.Init()) != 0 {
		return nil, false
	}
	uses := func(n ir.Node) bool { return n == pending }
	if call, ok := stmt.(*ir.CallExpr); ok {
		return nil, signals[directTarget(call)] == nil && !ir.Any(call, uses)
	}
	as, ok := stmt.(*ir.AssignStmt)
	if !ok || as.X != pending {
		return nil, false
	}
	update, ok := as.Y.(*ir.LogicalExpr)
	if !ok || update.Op() != ir.OOROR || len(update.Init()) != 0 || update.Y != pending {
		return nil, false
	}
	call, ok := update.X.(*ir.CallExpr)
	fn := directTarget(update.X)
	if !ok || signals[fn] == nil || signals.value(fn) || signals.owner(fn) || call.Fun != fn.Nname ||
		call.GoDefer || call.Type() != types.Types[types.TBOOL] || len(call.Init()) != 0 || ir.Any(call, uses) {
		return nil, false
	}
	return update, true
}

// Both the test and the clear must refer to the same bit of the
// same frame field. A separate bit represents each loop iteration.
func clearedRegistration(cond ir.Node, clear *ir.AssignOpStmt, frame, index *ir.Name, typ *types.Type) *types.Field {
	test, ok := cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.ONE || bound(test.Y, -1) != 0 {
		return nil
	}
	mask, ok := test.X.(*ir.BinaryExpr)
	if !ok || mask.Op() != ir.OAND {
		return nil
	}
	field, ok := mask.X.(*ir.SelectorExpr)
	if !ok || field.Op() != ir.ODOTPTR || field.X != frame || field.Type() != typ || field.Selection == nil || field.Selection.Type != typ {
		return nil
	}
	dst, ok := clear.X.(*ir.SelectorExpr)
	if !ok || dst.Op() != ir.ODOTPTR || dst.X != frame || dst.Selection != field.Selection || dst.Type() != typ {
		return nil
	}
	if !registrationBit(mask.Y, index, typ) || !registrationBit(clear.Y, index, typ) {
		return nil
	}
	return field.Selection
}

func registrationBit(n ir.Node, index *ir.Name, typ *types.Type) bool {
	shift, ok := n.(*ir.BinaryExpr)
	if !ok || shift.Op() != ir.OLSH || shift.X.Type() != typ || bound(shift.X, -1) != 1 {
		return false
	}
	conv, ok := shift.Y.(*ir.ConvExpr)
	return ok && (conv.Op() == ir.OCONV || conv.Op() == ir.OCONVNOP) && conv.Type().Kind() == types.TUINT && conv.X == index
}
