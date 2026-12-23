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
				trips = bound(loop.X, -1)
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
