// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// scheduledLoop asks whether a backedge is reachable without passing
// through the scheduler. Cut the loop at its header, omitting the
// one-time init. A continue still executes the post. Inner loops and
// callees have their own progress checks.
func scheduledLoop(loop *ir.ForStmt) bool {
	g := newForwardGraph()
	back := new(flowPoint)
	entry := g.iteration(loop, back)
	return g.mustSchedule(entry, back, nil, nil)
}

// iteration cuts a loop at the next condition. All continues to
// this loop pass through the post. A break or return leaves the
// region without needing to establish a fact for the next trip.
func (g *flowGraph) iteration(loop *ir.ForStmt, back *flowPoint) *flowPoint {
	post := back
	if loop.Post != nil {
		post = g.stmt(loop.Post, back, flowTargets{})
	}
	return g.list(loop.Body, post, flowTargets{}.enter(loop.Label, nil, post))
}

// scheduleProofs summarizes ordinary returns of checked error helpers.
// An imported fact is tied to the checked object version. Local helpers
// can be declared in any order. A cycle cannot prove itself.
type scheduleProofs map[*ir.Func]bool

func (proofs scheduleProofs) schedules(fn *ir.Func) bool {
	if fn == nil {
		return false
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	if !fact.ErrorResult {
		return false
	}
	if proofs == nil || !concreteDeclaration(fn) || descriptorOperation(fn) {
		return fact.Schedules
	}
	if result, seen := proofs[fn]; seen {
		return result
	}
	proofs[fn] = false
	g := newForwardGraph()
	end := new(flowPoint)
	entry := g.list(fn.Body, end, flowTargets{})
	proofs[fn] = g.mustSchedule(entry, end, proofs, nil)
	return proofs[fn]
}

// With a loop target, returns leave the loop. When summarizing a
// function, every reachable return must also have passed a scheduling
// point. A call in a skipped operand cannot discharge this obligation.
func (g *flowGraph) mustSchedule(entry, end *flowPoint, proofs scheduleProofs, nonempty *ir.Name) bool {
	if !g.valid {
		return false
	}
	seen := make(map[*flowPoint]bool)
	work := []*flowPoint{entry}
	found := false
	for len(work) > 0 {
		i := len(work) - 1
		p := work[i]
		work = work[:i]
		if p == nil || seen[p] {
			continue
		}
		seen[p] = true
		stmt := g.forward.stmt[p]
		if p == end || proofs != nil && stmt != nil && stmt.Op() == ir.ORETURN {
			return false
		}
		// Loop-variable rewriting can insert assignments and an exit
		// test before the poll. Check every path to the backedge in
		// the final graph. The cancellation audit separately checks
		// the guard, its cleanup and the return on shutdown.
		if guard, ok := stmt.(*ir.IfStmt); ok && proofs == nil && len(guard.Init()) == 0 && borrowRuntimeCall(guard.Cond) == "ownershipYield" {
			found = true
			continue
		}
		if call := statementCall(stmt); call != nil && (pollWaitCall(call) || proofs.schedules(errorTarget(call)) || proofs == nil && schedulesWithBuffer(call)) {
			found = true
			continue
		}
		next := g.forward.next[p]
		if nonempty != nil && len(next) == 2 {
			if edge, ok := nonemptyEdge(g.forward.predicate[p], nonempty); ok {
				next = next[edge : edge+1]
			}
		}
		work = append(work, next...)
	}
	return found
}

// Only a direct, unconditional call qualifies. In particular a channel
// operation can complete immediately on every iteration.
func statementCall(stmt ir.Node) *ir.CallExpr {
	if as, ok := stmt.(*ir.AssignStmt); ok && as.Op() == ir.OAS {
		stmt = as.Y
	}

	if as, ok := stmt.(*ir.AssignListStmt); ok && as.Op() == ir.OAS2FUNC && len(as.Rhs) == 1 {
		stmt = as.Rhs[0]
	}
	call, ok := stmt.(*ir.CallExpr)
	if !ok || call.GoDefer || call.IsDDD {
		return nil
	}
	return call
}

// A method may return immediately for a zero-length buffer, even if
// every other return passes through a scheduling point. Recheck its
// control flow under the precondition that this header is nonempty.
func (proofs scheduleProofs) schedulesNonempty(fn *ir.Func) bool {
	if !concreteDeclaration(fn) || !errorBufferMethod(fn.Type()) {
		return false
	}
	buf, _ := fn.Type().Param(0).Nname.(*ir.Name)
	if buf == nil || buf.Curfn != fn || buf.Class != ir.PPARAM || ir.Reassigned(buf) {
		return false
	}
	g := newForwardGraph()
	end := new(flowPoint)
	entry := g.list(fn.Body, end, flowTargets{})
	return g.mustSchedule(entry, end, proofs, buf)
}

// condition records the true successor first, including when it splits
// a short-circuit condition or reverses the branches of a negation.
func nonemptyEdge(cond ir.Node, buf *ir.Name) (int, bool) {
	test, ok := cond.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 {
		return 0, false
	}
	v, op, k := limitOperands(test)
	if !currentLength(v, buf) {
		return 0, false
	}
	switch op {
	case ir.ONE, ir.OGT:
		return 0, k == 0
	case ir.OEQ, ir.OLE:
		return 1, k == 0
	case ir.OGE:
		return 0, k == 1
	case ir.OLT:
		return 1, k == 1
	}
	return 0, false
}

// Consume the conditional effect only at a direct call with a proven
// argument. Never promote it to an unconditional scheduling summary.
func schedulesWithBuffer(call *ir.CallExpr) bool {
	if len(call.Args) != 2 || !typecheck.Target.OwnershipSummaries[errorTarget(call)].SchedulesNonempty {
		return false
	}
	arg := call.Args[1]
	if x, ok := arg.(*ir.Name); ok {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || as.X != x || !as.Def || x.Class != ir.PAUTO || x.IsClosureVar() || ir.Reassigned(x) {
			return false
		}
		arg = as.Y
	}
	m, ok := arg.(*ir.MakeExpr)
	return ok && m.Op() == ir.OMAKESLICE && bound(m.Len, -1) > 0
}
