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
	return g.mustSchedule(entry, back, nil)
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
	proofs[fn] = g.mustSchedule(entry, end, proofs)
	return proofs[fn]
}

// With a loop target, returns leave the loop. When summarizing a
// function, every reachable return must also have passed a scheduling
// point. A call in a skipped operand cannot discharge this obligation.
func (g *flowGraph) mustSchedule(entry, end *flowPoint, proofs scheduleProofs) bool {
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
		if proofs.schedules(statementTarget(stmt)) {
			found = true
			continue
		}
		work = append(work, g.forward.next[p]...)
	}
	return found
}

// Only a direct, unconditional call qualifies. In particular a channel
// operation can complete immediately on every iteration.
func statementTarget(stmt ir.Node) *ir.Func {
	if as, ok := stmt.(*ir.AssignListStmt); ok && as.Op() == ir.OAS2FUNC && len(as.Rhs) == 1 {
		stmt = as.Rhs[0]
	}
	call, ok := stmt.(*ir.CallExpr)
	if !ok || call.GoDefer || call.IsDDD {
		return nil
	}
	return errorTarget(call)
}
