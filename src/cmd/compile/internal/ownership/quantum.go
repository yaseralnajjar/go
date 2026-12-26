// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A termination proof alone does not make a loop short. Charge large
// and input-dependent computations to a frame-local iteration budget.
// Estimates can only omit an optional time slice. They never discharge
// the mandatory progress check on a potentially unbounded loop.
func quantumLoops(fn *ir.Func) map[ir.Node]bool {
	var charge map[ir.Node]bool
	// Start with the same unit of work that makes a compute dispatch
	// worthwhile. Divide instead of multiplying nested trip counts.
	budget := int64(parallelWork)
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		trips := int64(-1)
		switch loop := n.(type) {
		case *ir.RangeStmt:
			t := loop.X.Type()
			switch {
			case t.IsChan():
				trips = 0
			case t.IsArray():
				trips = t.NumElem()
			case t.IsInteger():
				// A proven ceiling also covers a computed count such as
				// workerID & mask. Unknown and oversized loops still poll.
				trips = indexIntervals(nil).integerTrips(loop.X)
			}
		case *ir.ForStmt:
			if k := counterTrips(loop); k > 1 {
				trips = k
			}
		default:
			return ir.DoChildren(n, visit)
		}
		saved := budget
		if trips != 0 && (trips < 0 || trips > budget) && !ir.Any(n, func(x ir.Node) bool { return x.Op() == ir.OGO }) {
			if charge == nil {
				charge = make(map[ir.Node]bool)
			}
			charge[n] = true
		}
		// A new phase after communication gets its own dispatch.
		// Repeated short inner loops in a pure computation share the
		// budget, even when neither trip count alone would exhaust it.
		if trips == 0 || ir.Any(n, schedulingBoundary) {
			budget = parallelWork
		} else if trips < 0 {
			budget = 0
		} else {
			budget /= trips
		}
		ir.DoChildren(n, visit)
		budget = saved
		return false
	}
	ir.DoChildren(fn, visit)
	return charge
}

// Count entries before any body-local allocations. All continue edges,
// including labeled ones, pass through this point on the next trip.
// Count down in a private scalar. Never use a user
// induction variable as a clock or read the range operand a second time.
func (c *checker) chargeLoop(pos src.XPos, body *ir.Nodes) {
	if c.quantum == nil {
		c.quantum = typecheck.TempAt(c.fn.Pos(), c.fn, types.Types[types.TUINT32])
	}
	step := typecheck.Stmt(ir.NewAssignOpStmt(pos, ir.OSUB, c.quantum, ir.NewInt(pos, 1)))
	expired := ir.NewBinaryExpr(pos, ir.OEQ, c.quantum, ir.NewInt(pos, 0))
	call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipQuantum"), nil, false)
	refill := typecheck.Stmt(ir.NewAssignStmt(pos, c.quantum, ir.NewInt(pos, parallelWork)))
	guard := typecheck.Stmt(ir.NewIfStmt(pos, expired, ir.Nodes{c.cancelGuard(call), refill}, nil))
	body.Prepend(guard, step)
}

// progressCode returns the statements visible on the continuing path
// of an instrumented loop. Structural proofs use this view for matching
// only. Write, escape and control-flow checks still see the complete IR.
// A conditional time slice is never itself evidence of loop progress.
func progressCode(fn *ir.Func, loop *ir.ForStmt) (entry, body ir.Nodes) {
	entry, body = fn.Body, loop.Body
	if len(body) < 2 {
		return
	}
	guard, ok := body[0].(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) != 2 {
		return
	}
	test, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.OEQ || len(test.Init()) != 0 || !exchangeTemp(fn, test.X, types.TUINT32) || !integerLiteral(test.Y, 0) {
		return
	}
	budget := test.X
	refill := func(n ir.Node) bool {
		as, ok := n.(*ir.AssignStmt)
		return ok && as.X == budget && as.Y != nil && len(as.Init()) == 0 && integerLiteral(as.Y, parallelWork)
	}
	step, ok := body[1].(*ir.AssignOpStmt)
	if !ok || step.AsOp != ir.OSUB || step.X != budget || len(step.Init()) != 0 || !integerLiteral(step.Y, 1) || !refill(guard.Body[1]) {
		return
	}
	stop, ok := guard.Body[0].(*ir.IfStmt)
	if !ok {
		return
	}
	call, ok := stop.Cond.(*ir.CallExpr)
	if !ok || !plainRuntimeCall(call, "ownershipQuantum", 0) || call.Type() != types.Types[types.TBOOL] {
		return
	}
	var helper *ir.Func
	if typecheck.Target.OwnershipCancel[fn] {
		helper = fn
	}
	if !frameStop(stop, helper) {
		return
	}
	if len(entry) > 0 && refill(entry[0]) {
		entry = entry[1:]
	}
	return entry, body[2:]
}
