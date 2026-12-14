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

// Scalar results have no spare sentinel. After unwindPlan.declare a
// fallible helper with pointer-free results also returns a final failure bit.
func (signals unwindPlan) value(fn *ir.Func) bool {
	return signals[fn] != nil && fn.Type().NumResults() > 1
}

// An expression statement still has to propagate a failure even if
// every value is discarded. Distinguish the actual body from calls
// nested in a condition, initializer, deferred call or go statement.
func discardedResult(parent ir.Node, call *ir.CallExpr) bool {
	switch n := parent.(type) {
	case *ir.Func:
		return slices.Contains(n.Body, ir.Node(call))
	case *ir.BlockStmt:
		return slices.Contains(n.List, ir.Node(call))
	case *ir.IfStmt:
		return slices.Contains(n.Body, ir.Node(call)) || slices.Contains(n.Else, ir.Node(call))
	case *ir.ForStmt:
		return slices.Contains(n.Body, ir.Node(call))
	case *ir.RangeStmt:
		return slices.Contains(n.Body, ir.Node(call))
	case *ir.CaseClause:
		return slices.Contains(n.Body, ir.Node(call))
	case *ir.CommClause:
		return slices.Contains(n.Body, ir.Node(call))
	}
	return false
}

// A direct call with discarded pointer-free results has no destination to
// commit. Still validate argument loans and consume any failure bit.
func (c *checker) discardValues(call *ir.CallExpr, fn *ir.Func) ir.Node {
	c.checkedCall(call, false)
	if !c.signals.value(fn) {
		return call
	}
	pos := call.Pos()
	results := fn.Type().Results()
	values := make(ir.Nodes, len(results)-1)
	for i := range values {
		values[i] = typecheck.TempAt(pos, c.fn, results[i].Type)
	}
	assign := ir.NewAssignListStmt(pos, ir.OAS2, values, ir.Nodes{call})
	return c.resultGuard(assign, call, fn, nil)
}

func valueOperand(stmt ir.Node) *ir.Node {
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if n.X != nil && n.X.Op() == ir.ONAME {
			return &n.Y
		}
	case *ir.ReturnStmt:
		if len(n.Results) == 1 {
			return &n.Results[0]
		}
	}
	return nil
}

// valueCalls returns the call slots of an eagerly evaluated pointer-free
// expression in lexical order. Only cross operations that cannot fail.
// A short-circuit operand, an index, or a trapping operation would need
// its own evaluation point. Stage nested arguments before their
// caller, leaving other argument lists intact for normal loan checking.
func valueCalls(stmt ir.Node) []*ir.Node {
	var calls []*ir.Node
	var collect func(*ir.Node) bool
	collect = func(slot *ir.Node) bool {
		v := *slot
		if v == nil || len(v.Init()) != 0 || v.Type() == nil || !plainResult(v.Type()) {
			return false
		}
		switch n := v.(type) {
		case *ir.CallExpr:
			if directTarget(n) == nil || n.GoDefer {
				return false
			}
			start := len(calls)
			for i := range n.Args {
				if !collect(&n.Args[i]) {
					calls = calls[:start]
					break
				}
			}
			calls = append(calls, slot)
			return true
		case *ir.BinaryExpr:
			switch n.Op() {
			case ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OOR, ir.OXOR, ir.OANDNOT,
				ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
				return collect(&n.X) && collect(&n.Y)
			}
		case *ir.UnaryExpr:
			switch n.Op() {
			case ir.OPLUS, ir.ONEG, ir.OBITNOT, ir.ONOT:
				return collect(&n.X)
			}
		case *ir.ConvExpr:
			return (n.Op() == ir.OCONV || n.Op() == ir.OCONVNOP) && collect(&n.X)
		default:
			return v.Op() == ir.ONAME || v.Op() == ir.OLITERAL
		}
		return false
	}
	if slot := valueOperand(stmt); slot != nil {
		if !collect(slot) {
			return nil
		}
		return calls
	}
	var values ir.Nodes
	switch n := stmt.(type) {
	case *ir.IfStmt:
		if !collect(&n.Cond) {
			return nil
		}
		return calls
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) {
			return nil
		}
		for _, dst := range n.Lhs {
			if dst.Op() != ir.ONAME || !ir.IsBlank(dst) && !plainResult(dst.Type()) {
				return nil
			}
		}
		values = n.Rhs
	case *ir.ReturnStmt:
		values = n.Results
	}
	for i := range values {
		if !collect(&values[i]) {
			return nil
		}
	}
	return calls
}

// Stage every call, including infallible siblings, before committing
// any destination. As in walk, calls precede ordinary scalar reads.
func (c *checker) guardValue(stmt ir.Node) {
	if len(c.signals) == 0 {
		return
	}
	calls := valueCalls(stmt)
	if !slices.ContainsFunc(calls, func(slot *ir.Node) bool { return c.signals.value(directTarget(*slot)) }) {
		return
	}
	for _, slot := range calls {
		call := (*slot).(*ir.CallExpr)
		if fn := directTarget(call); c.signals.value(fn) {
			*slot = c.stagedValue(stmt, call, fn)
			continue
		}
		c.copyOperand(call)
		tmp := typecheck.TempAt(call.Pos(), c.fn, call.Type())
		stmt.(ir.InitNode).PtrInit().Append(typecheck.Stmt(ir.NewAssignStmt(call.Pos(), tmp, call)))
		*slot = tmp
	}
}

func (c *checker) stagedValue(stmt ir.Node, call *ir.CallExpr, fn *ir.Func) ir.Node {
	if len(call.Init()) != 0 || call.GoDefer || call.Type() != fn.Type().Result(0).Type {
		reject(call, "panicking call needs an immediate result check")
		return call
	}
	c.checkedCall(call, false)
	value, check := c.singleResultGuard(call, fn, nil)
	stmt.(ir.InitNode).PtrInit().Append(check)
	return value
}

// singleResultGuard runs rollback before unwinding. A parallel assignment
// can own fresh pointer temporaries that are not yet in the frame's
// normal drop list.
func (c *checker) singleResultGuard(call *ir.CallExpr, fn *ir.Func, rollback ir.Nodes) (*ir.Name, ir.Node) {
	pos := call.Pos()
	value := typecheck.TempAt(pos, c.fn, call.Type())
	assign := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{value}, ir.Nodes{call})
	return value, c.resultGuard(assign, call, fn, rollback)
}

// The existing statement computes every result once into temporary
// slots. On failure none of the original destinations has been written.
func (c *checker) resultGuard(assign *ir.AssignListStmt, call *ir.CallExpr, fn *ir.Func, rollback ir.Nodes) ir.Node {
	pos := call.Pos()
	failed := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	call.SetType(fn.Type().ResultsTuple())
	assign.Lhs = append(assign.Lhs, failed)
	guard := ir.NewIfStmt(pos, failed, append(rollback, c.unwind(call)...), nil)
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{assign, guard}))
}

// The failure bit must control an immediate exit before any use of the
// value slot. Verify the final IR separately from construction.
func (signals unwindPlan) checkedValue(block *ir.BlockStmt) *ir.AssignListStmt {
	if len(block.List) != 2 {
		return nil
	}
	as, ok := block.List[0].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2FUNC || len(as.Lhs) < 2 || len(as.Rhs) != 1 || len(as.Init()) != 0 {
		return nil
	}
	call, ok := as.Rhs[0].(*ir.CallExpr)
	fn := directTarget(as.Rhs[0])
	if !ok || !signals.value(fn) || call.Type() != fn.Type().ResultsTuple() || len(call.Init()) != 0 || call.GoDefer {
		return nil
	}
	last := len(as.Lhs) - 1
	if fn.Type().NumResults() != len(as.Lhs) || fn.Type().Result(last).Type != types.Types[types.TBOOL] || !plainResults(fn.Type()) {
		return nil
	}
	slots := make(map[ir.Node]bool, len(as.Lhs))
	for i, x := range as.Lhs {
		name, ok := x.(*ir.Name)
		if !ok || slots[name] || !name.AutoTemp() || name.Class != ir.PAUTO || name.Type() != fn.Type().Result(i).Type || name.Addrtaken() {
			return nil
		}
		slots[name] = true
	}
	guard, ok := block.List[1].(*ir.IfStmt)
	if !ok || guard.Cond != as.Lhs[last] || len(guard.Init()) != 0 || len(guard.Else) != 0 ||
		len(guard.Body) == 0 || guard.Body[len(guard.Body)-1].Op() != ir.ORETURN {
		return nil
	}
	for _, stmt := range guard.Body {
		if ir.Any(stmt, func(n ir.Node) bool { return slots[n] }) {
			return nil
		}
	}
	return as
}
