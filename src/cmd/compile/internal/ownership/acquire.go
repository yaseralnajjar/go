// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// The target of the call is a newly declared slot or an isolated
// temporary. Check the failure sentinel before making the owner live.
func (c *checker) guardAcquisition(as *ir.AssignStmt, rollback ir.Nodes) ir.Node {
	pos := as.Pos()
	failed := ir.NewBinaryExpr(pos, ir.OEQ, as.X, ir.NewNilExpr(pos, as.X.Type()))
	body := append(rollback, c.unwind(as, panicOrigin{callee: directTarget(as.Y)})...)
	guard := ir.NewIfStmt(pos, failed, body, nil)
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{as, guard}))
}

func checkedAcquisition(b *ir.BlockStmt) bool {
	if len(b.List) != 2 || len(b.Init()) != 0 {
		return false
	}
	as, ok := b.List[0].(*ir.AssignStmt)
	guard, yes := b.List[1].(*ir.IfStmt)
	if !ok || !yes || as.Op() != ir.OAS {
		return false
	}
	slot, ok := as.X.(*ir.Name)
	if !ok || slot.Class != ir.PAUTO || !pointer(slot.Type()) || !slot.AutoTemp() && slot.Defn != as {
		return false
	}
	fn := directTarget(as.Y)
	if fn == nil || !freshPointerType(fn.Type()) || !types.Identical(slot.Type(), fn.Type().Result(0).Type) {
		return false
	}
	call := as.Y.(*ir.CallExpr)
	if call.Fun != fn.Nname || call.GoDefer || !types.Identical(call.Type(), slot.Type()) {
		return false
	}
	test, ok := guard.Cond.(*ir.BinaryExpr)
	return ok && test.Op() == ir.OEQ && len(test.Init()) == 0 && test.X == slot &&
		ir.IsNil(test.Y) && len(test.Y.Init()) == 0 &&
		failureExit(guard, func(n ir.Node) bool { return n == slot })
}

// A failure edge must leave the function instead of rejoining the
// path on which the protected operation succeeded.
func failureGuard(guard *ir.IfStmt) bool {
	return len(guard.Init()) == 0 && len(guard.Else) == 0 && len(guard.Body) != 0 && guard.Body[len(guard.Body)-1].Op() == ir.ORETURN
}

// A fallible call initializes its destinations only along the success
// edge. No operation on the failure edge may observe or release a result
// slot, even as a hidden operand of another operation. Older temporaries
// from a parallel assignment are checked separately by the rollback audit.
func failureExit(guard *ir.IfStmt, unavailable func(ir.Node) bool) bool {
	if !failureGuard(guard) {
		return false
	}
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		return unavailable(n) || ir.DoChildrenWithHidden(n, invalid)
	}
	for _, stmt := range guard.Body {
		if invalid(stmt) {
			return false
		}
	}
	return true
}
