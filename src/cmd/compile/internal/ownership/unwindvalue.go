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

// eagerOperands visits the children of an operation that neither
// branches nor traps. A false result stops the walk at the first
// operand that requires a separate evaluation point.
func eagerOperands(v ir.Node, visit func(*ir.Node) bool) bool {
	switch n := v.(type) {
	case *ir.BinaryExpr:
		switch n.Op() {
		case ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OOR, ir.OXOR, ir.OANDNOT,
			ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
			return visit(&n.X) && visit(&n.Y)
		}
	case *ir.UnaryExpr:
		switch n.Op() {
		case ir.OPLUS, ir.ONEG, ir.OBITNOT, ir.ONOT:
			return visit(&n.X)
		}
	case *ir.ConvExpr:
		return (n.Op() == ir.OCONV || n.Op() == ir.OCONVNOP) && visit(&n.X)
	default:
		return v.Op() == ir.ONAME || v.Op() == ir.OLITERAL
	}
	return false
}

// valueCalls finds direct calls in evaluation order. The first result
// identifies a short circuit: its calls may be used for planning, but
// must never be staged as one group. Keep the completed prefix before
// the first potentially trapping operand. Later calls stay in place so
// no call can move across that operand. A nested call with a complex
// argument is checked as a unit.
func valueCalls(stmt ir.Node) (*ir.Node, []*ir.Node) {
	var calls []*ir.Node
	var collect func(*ir.Node) bool
	collect = func(slot *ir.Node) bool {
		v := *slot
		if v == nil || len(v.Init()) != 0 || v.Type() == nil || !plainResult(v.Type()) && !(v.Op() == ir.OLITERAL && v.Type().IsString()) {
			return false
		}
		switch n := v.(type) {
		case *ir.IndexExpr:
			// Like walk.order, leave a simple table read in place.
			// Neither a named base nor a scalar constant key can
			// introduce a call, a panic or a borrowed temporary.
			return n.Op() == ir.OINDEXMAP && !n.Assigned && n.X.Op() == ir.ONAME &&
				len(n.X.Init()) == 0 && n.Index.Op() == ir.OLITERAL && len(n.Index.Init()) == 0 &&
				wordScalar(n.Index.Type()) && ScalarMapType(n.X.Type())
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
		}
		return eagerOperands(v, collect)
	}
	if root := logicalTerms(stmt, func(slot *ir.Node) { collect(slot) }); root != nil {
		return root, calls
	}
	if slot := testOperand(stmt); slot != nil {
		collect(slot)
		return nil, calls
	}
	var values ir.Nodes
	switch n := stmt.(type) {
	case *ir.CallExpr:
		if !eagerCall(n) {
			return nil, nil
		}
		values = n.Args
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) {
			return nil, nil
		}
		for _, dst := range n.Lhs {
			if dst.Op() != ir.ONAME || !ir.IsBlank(dst) && !plainResult(dst.Type()) {
				return nil, nil
			}
		}
		values = n.Rhs
	case *ir.ReturnStmt:
		values = n.Results
	}
	for i := range values {
		if !collect(&values[i]) {
			break
		}
	}
	return nil, calls
}

// Stage every call, including infallible siblings, before committing
// any destination. As in walk, calls precede ordinary scalar reads.
func (c *checker) guardValue(stmt ir.Node, direct bool) {
	frame := c.frame != nil && direct && c.handlesFault()
	if len(c.signals) == 0 && !frame {
		return
	}
	root, calls := valueCalls(stmt)
	fallible := slices.ContainsFunc(calls, func(slot *ir.Node) bool { return c.signals.value(directTarget(*slot)) })
	if root != nil {
		// Expose each exit to the ordinary statement checker, including
		// the allocation audit. Each side gets its own live prefix and
		// only a completed evaluation commits the destination.
		if (fallible || frame && implicitFault(stmt)) && (direct || c.frame == nil) {
			body := splitLogical(c.fn, root)
			stmt.(ir.InitNode).PtrInit().Append(c.block(body)...)
		}
		return
	}
	if !fallible {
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
	want, result := call.Type(), fn.Type().Result(0).Type
	reshape := result.IsShape() && scalar(result) && recoveryShape(fn) && types.Identical(want, result)
	if len(call.Init()) != 0 || call.GoDefer || want != result && !reshape {
		reject(call, "panicking call needs an immediate result check")
		return call
	}
	c.checkedCall(call, false)
	// The guard must receive the exact result type of the shape
	// function. Restore the caller's scalar type only on success.
	call.SetType(result)
	value, check := c.singleResultGuard(call, fn, nil)
	stmt.(ir.InitNode).PtrInit().Append(check)
	return typecheck.ConvNop(value, want)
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
	return c.signalGuard(assign, call, fn, append(rollback, c.unwind(call, panicOrigin{callee: fn})...))
}

// A failed call must leave the frame before any result can be observed.
// Panic and scheduler shutdown share this convention but have different
// cleanup obligations on the failure edge.
func (c *checker) signalGuard(assign *ir.AssignListStmt, call *ir.CallExpr, fn *ir.Func, failure ir.Nodes) ir.Node {
	pos := call.Pos()
	failed := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	// The original reshape applies to a single scalar. Applying
	// it to the tuple would convert result zero into the entire
	// tuple in SSA. The guard consumes the exact signature instead.
	call.Reshape = false
	call.SetType(fn.Type().ResultsTuple())
	assign.Lhs = append(assign.Lhs, failed)
	guard := ir.NewIfStmt(pos, failed, failure, nil)
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{assign, guard}))
}

// The failure bit must control an immediate exit before any use of the
// value slot. Verify the final IR separately from construction.
func (signals unwindPlan) checkedValue(block *ir.BlockStmt) *ir.AssignListStmt {
	as := checkedResultBlock(block)
	if as == nil || !signals.value(directTarget(as.Rhs[0])) || !plainSignal(as) && !ownedSignal(as) && !checkedErrorSignal(as) {
		return nil
	}
	return as
}

func checkedErrorSignal(as *ir.AssignListStmt) bool {
	fn := directTarget(as.Rhs[0])
	fact := typecheck.Target.OwnershipSummaries[fn]
	return len(as.Init()) == 0 && fact.Unwinds && staticErrorSignal(fn, fact)
}

func checkedSignal(block *ir.BlockStmt) *ir.AssignListStmt {
	as := checkedResultBlock(block)
	if as == nil || !plainSignal(as) {
		return nil
	}
	return as
}

func plainSignal(as *ir.AssignListStmt) bool {
	return len(as.Init()) == 0 && plainResults(directTarget(as.Rhs[0]).Type())
}

// Validate the common call, result slots and failure edge before
// checking the calling convention specific to the result types.
func checkedResultBlock(block *ir.BlockStmt) *ir.AssignListStmt {
	if len(block.Init()) != 0 || len(block.List) != 2 {
		return nil
	}
	as, ok := block.List[0].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2FUNC || len(as.Lhs) < 2 || len(as.Rhs) != 1 {
		return nil
	}
	call, ok := as.Rhs[0].(*ir.CallExpr)
	fn := directTarget(as.Rhs[0])
	if !ok || fn == nil || call.Reshape || call.Type() != fn.Type().ResultsTuple() || len(call.Init()) != 0 || call.GoDefer {
		return nil
	}
	last := len(as.Lhs) - 1
	if fn.Type().NumResults() != len(as.Lhs) || !failureBit(fn.Type()) {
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
	if !ok || guard.Cond != as.Lhs[last] || !failureExit(guard, func(n ir.Node) bool { return slots[n] }) {
		return nil
	}
	return as
}
