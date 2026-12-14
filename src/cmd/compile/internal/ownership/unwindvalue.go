// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// An integer or boolean has no spare sentinel. A private helper returns
// its value and a separate failure bit. Only this result form has two
// components after unwindPlan.declare.
func (signals unwindPlan) value(fn *ir.Func) bool {
	return signals[fn] != nil && fn.Type().NumResults() == 2
}

// Treat a discarded scalar result just like an assignment to the
// blank identifier. The helper can still fail, and the failure bit
// must be consumed before the next statement. Only rewrite calls in
// statement lists. In particular, leave go and defer calls alone.
func explicitDiscards(fn *ir.Func) {
	normalize := func(list ir.Nodes) {
		for i, n := range list {
			callee := directTarget(n)
			if callee == nil || len(n.Init()) != 0 || !privateHelper(callee) || callee.Type().NumResults() != 1 || !scalar(callee.Type().Result(0).Type) {
				continue
			}
			list[i] = typecheck.Stmt(ir.NewAssignStmt(n.Pos(), ir.BlankNode, n))
		}
	}
	normalize(fn.Body)
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch s := n.(type) {
		case *ir.BlockStmt:
			normalize(s.List)
		case *ir.IfStmt:
			normalize(s.Body)
			normalize(s.Else)
		case *ir.ForStmt:
			normalize(s.Body)
		case *ir.RangeStmt:
			normalize(s.Body)
		case *ir.CaseClause:
			normalize(s.Body)
		case *ir.CommClause:
			normalize(s.Body)
		}
	})
}

func valueOperand(stmt ir.Node) *ir.Node {
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if n.X.Op() == ir.ONAME {
			return &n.Y
		}
	case *ir.ReturnStmt:
		if len(n.Results) == 1 {
			return &n.Results[0]
		}
	}
	return nil
}

// Preserve assignment order. Check both outputs in temporary slots before
// updating a destination that may be observed by deferred calls. Returning
// a checked result stages it in exactly the same way.
func (c *checker) guardValue(stmt ir.Node) {
	slot := valueOperand(stmt)
	if slot == nil {
		return
	}
	fn := directTarget(*slot)
	if !c.signals.value(fn) {
		return
	}
	call := (*slot).(*ir.CallExpr)
	if len(call.Init()) != 0 || call.GoDefer || call.Type() != fn.Type().Result(0).Type {
		reject(call, "panicking scalar call requires a direct assignment or return")
		return
	}
	c.checkedCall(call, false)
	pos := call.Pos()
	value := typecheck.TempAt(pos, c.fn, call.Type())
	failed := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	call.SetType(fn.Type().ResultsTuple())
	assign := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{value, failed}, ir.Nodes{call})
	guard := ir.NewIfStmt(pos, failed, c.unwind(call), nil)
	check := typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{assign, guard}))
	stmt.(ir.InitNode).PtrInit().Append(check)
	*slot = value
}

// The failure bit must control an immediate exit before any use of the
// value slot. Verify the final IR separately from construction.
func (signals unwindPlan) checkedValue(block *ir.BlockStmt) *ir.AssignListStmt {
	if len(block.List) != 2 {
		return nil
	}
	as, ok := block.List[0].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2FUNC || len(as.Lhs) != 2 || len(as.Rhs) != 1 || len(as.Init()) != 0 {
		return nil
	}
	call, ok := as.Rhs[0].(*ir.CallExpr)
	fn := directTarget(as.Rhs[0])
	if !ok || !signals.value(fn) || call.Type() != fn.Type().ResultsTuple() || len(call.Init()) != 0 || call.GoDefer {
		return nil
	}
	for i, x := range as.Lhs {
		name, ok := x.(*ir.Name)
		if !ok || !name.AutoTemp() || name.Class != ir.PAUTO || name.Type() != fn.Type().Result(i).Type || name.Addrtaken() {
			return nil
		}
	}
	guard, ok := block.List[1].(*ir.IfStmt)
	if !ok || as.Lhs[0] == as.Lhs[1] || guard.Cond != as.Lhs[1] || len(guard.Init()) != 0 || len(guard.Else) != 0 ||
		len(guard.Body) == 0 || guard.Body[len(guard.Body)-1].Op() != ir.ORETURN {
		return nil
	}
	for _, stmt := range guard.Body {
		if ir.Any(stmt, func(n ir.Node) bool { return n == as.Lhs[0] || n == as.Lhs[1] }) {
			return nil
		}
	}
	return as
}
