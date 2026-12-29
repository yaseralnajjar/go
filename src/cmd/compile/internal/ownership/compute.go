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
	launch map[*ir.Func]bool     // batch at entry
	resume map[ir.Node]bool      // batch before this statement
	inputs map[ir.Node]workInput // request only when the input is large enough
}

func channelOperand(n ir.Node) bool {
	return n.Type() != nil && n.Type().IsChan()
}

// A worker can leave a helper thread whenever the scheduler takes
// control. These are scheduling hints only. In particular a call that
// may suspend is not a proof of progress on every return.
func schedulingBoundary(n ir.Node) bool {
	if channelOperand(n) || n.Op() == ir.OGO {
		return true
	}
	call, ok := n.(*ir.CallExpr)
	if !ok {
		return false
	}
	callee := staticTarget(call)
	if callee == nil {
		return false
	}
	pkg := typecheck.Target
	return pkg.OwnershipCancel[callee] || pkg.OwnershipSummaries[callee].Schedules ||
		sleepFunction(callee) || schedulesDescriptor(callee)
}

// Find the first large computation from entry or after each possible
// suspension. A boundary on a loop exit need not split the cost of
// preceding iterations. Check the paths that return to the header.
func (p computePhases) scan(fn *ir.Func) {
	g := newForwardGraph()
	f := g.forward
	f.entries = make(map[ir.Node]*flowPoint)
	polls := make(map[*ir.ForStmt]bool)
	boundary := func(n ir.Node) bool {
		loop, ok := n.(*ir.ForStmt)
		if !ok {
			return schedulingBoundary(n)
		}
		if _, seen := polls[loop]; !seen {
			polls[loop] = !LoopProgress(fn, loop)
		}
		return polls[loop]
	}
	mixed := make(map[ir.Node]bool)
	new(lexicalScope).walk(fn.Body, func(stmt ir.Node, _ *lexicalScope) {
		if p.work.estimate(stmt) < parallelWork {
			input := p.work.input(fn, stmt)
			if input.name == nil {
				return
			}
			p.inputs[stmt] = input
		}
		if ir.Any(stmt, boundary) {
			switch stmt.(type) {
			case *ir.ForStmt, *ir.RangeStmt:
				mixed[stmt] = true
			default:
				return
			}
		}
		f.entries[stmt] = nil
	})
	if len(f.entries) == 0 {
		return
	}

	// Track occurrences, not names. The same helper or channel may be
	// used on different paths or in different phases of the same loop.
	cuts := make(map[*flowPoint]bool)
	f.operand = func(n ir.Node, at *flowPoint) {
		if schedulingBoundary(n) {
			cuts[at] = true
		}
	}
	f.headers = make(map[*flowPoint]ir.Node)
	entry := g.list(fn.Body, nil, flowTargets{})
	if !g.valid {
		return
	}
	jobs := make(map[*flowPoint]ir.Node, len(f.entries))
	for stmt, at := range f.entries {
		if !mixed[stmt] {
			jobs[at] = stmt
		}
	}
	// A channel range receives at each step. A polling loop may yield
	// on any trip, including after a labeled continue. Mark its header
	// conservatively even when the next condition could exit the loop.
	for at, n := range f.headers {
		switch loop := n.(type) {
		case *ir.ForStmt:
			if boundary(loop) {
				cuts[at] = true
			}
		case *ir.RangeStmt:
			if loop.X.Type().IsChan() {
				cuts[at] = true
			}
		}
	}
	for head, loop := range f.headers {
		if mixed[loop] {
			at := f.entries[loop]
			if uninterruptedLoop(at, head, cuts) {
				jobs[at] = loop
			}
		}
	}
	p.dispatch(fn, f, entry, jobs, cuts)
}

// Walk back from the next iteration, stopping before the one-time
// entry. This includes initializers, condition operands, post statements
// and labeled continues, but excludes branches that leave the loop.
// Require a backedge and no potential suspension on any returning path.
// This is a scheduling estimate only. Exit paths retain their own cuts.
func uninterruptedLoop(entry, head *flowPoint, cuts map[*flowPoint]bool) bool {
	if entry == nil {
		return false
	}
	seen := map[*flowPoint]bool{entry: true}
	work := []*flowPoint{head}
	repeats := false
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[p] {
			if p == head {
				repeats = true
			}
			continue
		}
		if cuts[p] {
			return false
		}
		seen[p] = true
		work = append(work, p.pred...)
	}
	return repeats
}

// A launch hint applies before the worker starts. A resume request
// belongs to a source statement, before any new arguments or owners.
// A fixed request covers the path through the next suspension.
// A conditional request covers only the path that takes it.
func (p computePhases) dispatch(fn *ir.Func, f *forwardFlow, entry *flowPoint, jobs map[*flowPoint]ir.Node, cuts map[*flowPoint]bool) {
	const (
		launch = iota
		resume
		running
	)
	checkFlowStates(f, entry, launch, func(at *flowPoint, phase int) (int, bool) {
		if job := jobs[at]; job != nil {
			if p.inputs[job].name != nil {
				// The guard can fail. A later job on the same path
				// must still get its own scheduling opportunity.
				if phase != running {
					p.resume[job] = true
					phase = resume
				}
			} else {
				switch phase {
				case launch:
					p.launch[fn] = true
				case resume:
					p.resume[job] = true
				}
				phase = running
			}
		}
		if cuts[at] {
			phase = resume
		}
		return phase, true
	})
}

// Estimate the largest computation before a helper's first known
// scheduling boundary. Work propagates through direct calls in the same order
// as other package summaries. A cycle cannot amplify its own cost.
func planCompute(funcs []*ir.Func, local map[*ir.Func]bool, descent recursionPlan) computePhases {
	var phases computePhases
	phases.work = make(workEstimates)
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			phases.work.recursive(group, local, descent)
			return
		}
		for _, fn := range group {
			if !local[fn] {
				continue
			}
			var work ir.OwnershipWork
			for _, stmt := range fn.Body {
				if ir.Any(stmt, schedulingBoundary) {
					break
				}
				work.Work = max(work.Work, uint32(phases.work.estimate(stmt)))
				phases.work.input(fn, stmt).record(fn, &work)
			}
			if work.Work > 1 || work.WorkParam != 0 {
				phases.work[fn] = work
			}
		}
	})
	for _, fn := range funcs {
		if handoffWorker(fn) {
			if phases.launch == nil {
				phases.launch = make(map[*ir.Func]bool)
				phases.resume = make(map[ir.Node]bool)
				phases.inputs = make(map[ir.Node]workInput)
			}
			phases.scan(fn)
		}
	}
	return phases
}

type workEstimates map[*ir.Func]ir.OwnershipWork

// Estimate one unit per element of the leading measure, as for a range
// loop. A call can forward the input unchanged or consume one element.
// Ignore logarithmic descents and resets of secondary measures. Never
// feed a cost back into its own component or infer scheduling safety here.
func (cost workEstimates) recursive(group []*ir.Func, local map[*ir.Func]bool, descent recursionPlan) {
	members := make(map[*ir.Func]bool, len(group))
	for _, fn := range group {
		x := descent[fn].param
		if !local[fn] || x == nil || !workType(x.Type()) || fn.Type().NumRecvs() != 0 {
			return
		}
		members[fn] = true
	}
	for _, fn := range group {
		x := descent[fn].param
		if ir.Any(fn, func(n ir.Node) bool {
			if schedulingBoundary(n) {
				return true
			}
			to := directTarget(n)
			if !members[to] {
				return false
			}
			args, i := n.(*ir.CallExpr).Args, descent[to].index
			if i >= len(args) {
				return true
			}
			v := args[i]
			if v == x || unitStep(v, x, ir.OSUB) {
				return false
			}
			s, ok := v.(*ir.SliceExpr)
			return !ok || s.X != x || s.Low == nil || !integerLiteral(s.Low, 1) || s.High != nil || s.Max != nil
		}) {
			return
		}
	}
	for _, fn := range group {
		cost[fn] = ir.OwnershipWork{WorkParam: descent[fn].index + 1, WorkScale: 1}
	}
}

// Attach scheduling information only to independently checked functions.
// Computing a cost must never manufacture a missing borrow summary.
func (cost workEstimates) publish(pkg *ir.Package) {
	for fn, work := range cost {
		if fact, ok := pkg.OwnershipSummaries[fn]; ok {
			fact.OwnershipWork = work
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
		model := cost.target(x)
		work = int64(model.Work)
		if i := model.WorkParam; i > 0 && i <= len(x.Args) && x.Args[i-1].Type().IsInteger() {
			if count := bound(x.Args[i-1], -1); count >= 0 {
				work = max(work, repeatedWork(count, int64(model.WorkScale)))
			}
		}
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
