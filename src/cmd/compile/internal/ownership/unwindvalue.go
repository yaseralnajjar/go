// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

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

// parallelValues identifies expressions whose calls can be staged
// before the assignment. No destination has an address computation to
// preserve. Keep calls in source order and leave ordinary scalar reads
// in the assignment, as in walk's ordering of calls before plain names.
func parallelValues(stmt ir.Node) ir.Nodes {
	var values ir.Nodes
	switch n := stmt.(type) {
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) {
			return nil
		}
		for _, dst := range n.Lhs {
			if dst.Op() != ir.ONAME || !ir.IsBlank(dst) && !scalar(dst.Type()) {
				return nil
			}
		}
		values = n.Rhs
	case *ir.ReturnStmt:
		values = n.Results
	}
	if len(values) < 2 {
		return nil
	}
	for _, v := range values {
		if len(v.Init()) != 0 || v.Type() == nil || !scalar(v.Type()) {
			return nil
		}
		switch v.Op() {
		case ir.ONAME, ir.OLITERAL:
		case ir.OCALLFUNC:
			if directTarget(v) == nil {
				return nil
			}
		default:
			return nil
		}
	}
	return values
}

// Preserve assignment order. Check both outputs in temporary slots before
// updating a destination that may be observed by deferred calls. Returning
// a checked result stages it in exactly the same way.
func (c *checker) guardValue(stmt ir.Node) {
	if len(c.signals) == 0 {
		return
	}
	if slot := valueOperand(stmt); slot != nil {
		if fn := directTarget(*slot); c.signals.value(fn) {
			*slot = c.stagedValue(stmt, (*slot).(*ir.CallExpr), fn)
		}
		return
	}
	values := parallelValues(stmt)
	if !slices.ContainsFunc(values, func(v ir.Node) bool { return c.signals.value(directTarget(v)) }) {
		return
	}
	// A successful earlier call can change state seen by a later one.
	// Stage the infallible calls too. Only commit once all have returned.
	for i, v := range values {
		fn := directTarget(v)
		if fn == nil {
			continue
		}
		if c.signals.value(fn) {
			values[i] = c.stagedValue(stmt, v.(*ir.CallExpr), fn)
			continue
		}
		c.value(v)
		tmp := typecheck.TempAt(v.Pos(), c.fn, v.Type())
		stmt.(ir.InitNode).PtrInit().Append(typecheck.Stmt(ir.NewAssignStmt(v.Pos(), tmp, v)))
		values[i] = tmp
	}
}

func (c *checker) stagedValue(stmt ir.Node, call *ir.CallExpr, fn *ir.Func) ir.Node {
	if len(call.Init()) != 0 || call.GoDefer || call.Type() != fn.Type().Result(0).Type {
		reject(call, "panicking scalar call requires a direct assignment or return")
		return call
	}
	c.checkedCall(call, false)
	value, check := c.scalarGuard(call, fn, nil)
	stmt.(ir.InitNode).PtrInit().Append(check)
	return value
}

// scalarGuard runs rollback before unwinding. A parallel assignment
// can own fresh pointer temporaries that are not yet in the frame's
// normal drop list.
func (c *checker) scalarGuard(call *ir.CallExpr, fn *ir.Func, rollback ir.Nodes) (*ir.Name, ir.Node) {
	pos := call.Pos()
	value := typecheck.TempAt(pos, c.fn, call.Type())
	failed := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	call.SetType(fn.Type().ResultsTuple())
	assign := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{value, failed}, ir.Nodes{call})
	guard := ir.NewIfStmt(pos, failed, append(rollback, c.unwind(call)...), nil)
	check := typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{assign, guard}))
	return value, check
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
