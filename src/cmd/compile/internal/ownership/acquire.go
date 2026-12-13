// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// The target of the call is a newly declared slot or an isolated
// temporary. Check the failure sentinel before making the owner live.
func (c *checker) guardAcquisition(as *ir.AssignStmt, rollback ir.Nodes) ir.Node {
	pos := as.Pos()
	failed := ir.NewBinaryExpr(pos, ir.OEQ, as.X, ir.NewNilExpr(pos, as.X.Type()))
	body := append(rollback, c.unwind(as)...)
	guard := ir.NewIfStmt(pos, failed, body, nil)
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{as, guard}))
}

func checkedAcquisition(b *ir.BlockStmt) bool {
	if len(b.List) != 2 {
		return false
	}
	as, ok := b.List[0].(*ir.AssignStmt)
	guard, yes := b.List[1].(*ir.IfStmt)
	if !ok || !yes || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) == 0 || guard.Body[len(guard.Body)-1].Op() != ir.ORETURN {
		return false
	}
	slot, ok := as.X.(*ir.Name)
	if !ok || slot.Class != ir.PAUTO || !pointer(slot.Type()) || !slot.AutoTemp() && slot.Defn != as || directTarget(as.Y) == nil {
		return false
	}
	test, ok := guard.Cond.(*ir.BinaryExpr)
	return ok && test.Op() == ir.OEQ && len(test.Init()) == 0 && test.X == as.X && ir.IsNil(test.Y)
}
