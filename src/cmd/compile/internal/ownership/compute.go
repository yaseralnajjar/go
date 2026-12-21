// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// parallelWork is the scheduling threshold for a computation between
// communications. The estimate can be wrong in either direction. It
// never authorizes a launch, removes a poll or discharges a loan.
const parallelWork = 1 << 20

type computePhases struct {
	work   workEstimates
	launch map[*ir.Func]bool // batch at entry
	resume map[ir.Node]bool  // batch before this statement
}

func channelOperand(n ir.Node) bool {
	return n.Type() != nil && n.Type().IsChan()
}

func usesChannel(stmt ir.Node) bool { return ir.Any(stmt, channelOperand) }

// A communication can bring a worker back to the scheduler thread.
// Find the first large computation on each path from entry or from a
// communication. Use the same control flow as the lifetime checker so
// a continue, break or early return cannot spill into a sibling arm.
func (p computePhases) scan(fn *ir.Func) {
	g := newForwardGraph()
	f := g.forward
	f.entries = make(map[ir.Node]*flowPoint)
	new(lexicalScope).walk(fn.Body, func(stmt ir.Node, _ *lexicalScope) {
		if p.work.estimate(stmt) >= parallelWork && !usesChannel(stmt) {
			f.entries[stmt] = nil
		}
	})
	if len(f.entries) == 0 {
		return
	}
	// Queries and calls using a channel can also end a helper batch.
	// Track occurrences instead of names. Two uses of the same channel
	// can belong to different paths or phases.
	comms := make(map[*flowPoint]bool)
	f.operand = func(n ir.Node, at *flowPoint) {
		if channelOperand(n) {
			comms[at] = true
		}
	}
	entry := g.list(fn.Body, nil, flowTargets{})
	if !g.valid {
		return
	}
	jobs := make(map[*flowPoint]ir.Node, len(f.entries))
	for stmt, at := range f.entries {
		jobs[at] = stmt
	}
	// The range expression is evaluated once. Each step is a new
	// communication, even when the receive does not block.
	for at, stmt := range f.stmt {
		if loop, ok := stmt.(*ir.RangeStmt); ok && loop.X.Type().IsChan() {
			comms[at] = true
		}
	}
	p.dispatch(fn, f, entry, jobs, comms)
}

// A launch hint applies before the worker starts. A resume request
// belongs to a source statement, before any new arguments or owners.
// Keep walking after a job to discover the next communication, but
// never request a second dispatch on a straight-line computation.
func (p computePhases) dispatch(fn *ir.Func, f *forwardFlow, entry *flowPoint, jobs map[*flowPoint]ir.Node, comms map[*flowPoint]bool) {
	const (
		launch = iota
		resume
		running
	)
	type state struct {
		at    *flowPoint
		phase int
	}
	seen := make(map[state]bool)
	work := []state{{entry, launch}}
	for len(work) != 0 {
		s := work[len(work)-1]
		work = work[:len(work)-1]
		if s.at == nil || seen[s] {
			continue
		}
		seen[s] = true
		if job := jobs[s.at]; job != nil {
			switch s.phase {
			case launch:
				p.launch[fn] = true
			case resume:
				p.resume[job] = true
			}
			s.phase = running
		}
		if comms[s.at] {
			s.phase = resume
		}
		for _, next := range f.next[s.at] {
			work = append(work, state{next, s.phase})
		}
	}
}

// Estimate the largest computation before a helper's first channel
// operation. Work propagates through direct calls in the same order
// as other package summaries. A cycle cannot amplify its own cost.
func planCompute(funcs []*ir.Func, local map[*ir.Func]bool) computePhases {
	var phases computePhases
	phases.work = make(workEstimates)
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if !local[fn] {
				continue
			}
			var work int64
			for _, stmt := range fn.Body {
				if usesChannel(stmt) {
					break
				}
				work = max(work, phases.work.estimate(stmt))
			}
			if work > 1 {
				phases.work[fn] = uint32(work)
			}
		}
	})
	for _, fn := range funcs {
		if handoffWorker(fn) {
			if phases.launch == nil {
				phases.launch = make(map[*ir.Func]bool)
				phases.resume = make(map[ir.Node]bool)
			}
			phases.scan(fn)
		}
	}
	return phases
}

type workEstimates map[*ir.Func]uint32

// Attach scheduling information only to independently checked functions.
// Computing a cost must never manufacture a missing borrow summary.
func (cost workEstimates) publish(pkg *ir.Package) {
	for fn, work := range cost {
		if fact, ok := pkg.OwnershipSummaries[fn]; ok {
			fact.Work = work
			saveSummary(pkg, fn, fact)
		}
	}
}

// Count repeated operations, saturating both factors before multiplication.
// A unit of work per trip retains the estimate for a simple accumulator.
// A call contributes its callee's estimate, including across packages.
func (cost workEstimates) estimate(n ir.Node) int64 {
	if n == nil {
		return 0
	}
	var work int64
	switch x := n.(type) {
	case *ir.ClosureExpr, *ir.GoDeferStmt:
		return 0
	case *ir.RangeStmt:
		// The range expression is evaluated once.
		trips := int64(1)
		switch t := x.X.Type(); {
		case t.IsInteger():
			if count := bound(x.X, -1); count >= 0 {
				trips = count
			}
		case t.IsArray():
			trips = t.NumElem()
		}
		return min(parallelWork, cost.estimate(x.X)+repeatedWork(trips, cost.body(x.Body)))
	case *ir.ForStmt:
		return repeatedWork(counterTrips(x), cost.estimate(x.Cond)+cost.body(x.Body))
	case *ir.CallExpr:
		fn := directTarget(x)
		work = int64(max(cost[fn], typecheck.Target.OwnershipSummaries[fn].Work))
	case *ir.AssignOpStmt, *ir.BinaryExpr:
		work = 1
	}
	ir.DoChildren(n, func(child ir.Node) bool {
		work = min(parallelWork, work+cost.estimate(child))
		return work >= parallelWork
	})
	return work
}

func (cost workEstimates) body(body ir.Nodes) int64 {
	var work int64
	for _, stmt := range body {
		work += cost.estimate(stmt)
		if work >= parallelWork {
			return parallelWork
		}
	}
	return work
}

func repeatedWork(trips, work int64) int64 {
	return min(parallelWork, min(parallelWork, trips)*min(parallelWork, max(1, work)))
}

// Estimate a unit counter's span from a constant header limit or
// an early exit. Subtract only nonnegative int64 operands. The
// separate progress proof still checks the direction, every path
// to the update and the possibility of overflow.
func counterTrips(loop *ir.ForStmt) int64 {
	step, ok := loop.Post.(*ir.AssignOpStmt)
	if !ok || step.AsOp != ir.OADD && step.AsOp != ir.OSUB || !integerLiteral(step.Y, 1) {
		return 1
	}
	i, ok := step.X.(*ir.Name)
	if !ok {
		return 1
	}
	def, ok := i.Defn.(*ir.AssignStmt)
	if !ok || !def.Def || def.X != i {
		return 1
	}
	start := bound(def.Y, -1)
	if start < 0 {
		return 1
	}
	span := func(n ir.Node) int64 {
		test, ok := n.(*ir.BinaryExpr)
		if !ok {
			return 0
		}
		switch test.Op() {
		case ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OEQ, ir.ONE:
		default:
			return 0
		}
		x, y := test.X, test.Y
		if y == i {
			x, y = y, x
		}
		if x != i {
			return 0
		}
		end := bound(y, -1)
		if end < 0 {
			return 0
		}
		if step.AsOp == ir.OSUB {
			return start - end
		}
		return end - start
	}
	if n := span(loop.Cond); n > 0 {
		return n
	}
	for _, stmt := range loop.Body {
		if branch, ok := stmt.(*ir.IfStmt); ok && len(branch.Body) != 0 {
			switch branch.Body[len(branch.Body)-1].Op() {
			case ir.OBREAK, ir.ORETURN:
				if n := span(branch.Cond); n > 0 {
					return n
				}
			}
		}
	}
	return 1
}
