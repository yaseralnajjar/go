// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Shutdown can interrupt a sleep or a loop poll. Returning normally
// from a helper would resume user code. Carry cancellation back to
// the scheduler entry, dropping the live owners of each intervening
// frame. Unlike Goexit, process shutdown must not run user defers.
func planCancellation(pkg *ir.Package, results *cancelResults, waits contextSignals) {
	if base.Ctxt.Pkgpath != "main" {
		return
	}
	var main *ir.Func
	for _, fn := range pkg.Funcs {
		if fn.Sym().Name == "main" && concreteBody(fn) {
			main = fn
			break
		}
	}
	if main == nil || !ir.Any(main, func(n ir.Node) bool { return n.Op() == ir.OGO }) {
		return
	}
	// Follow the reverse call graph once. A launch terminates the
	// propagation. A normal call to the same worker is never a launch.
	callers, work := cancellationSources(pkg, main, waits)
	var slicesPending bool
	helpers := make(map[*ir.Func]bool)
	for len(work) > 0 {
		fn := work[0]
		work = work[1:]
		if fn == main || handoffWorker(fn) || helpers[fn] {
			continue
		}
		if !privateHelper(fn) || !plainResults(fn.Type()) && !sliceSignal(fn) || !concreteBody(fn) {
			reject(fn, "suspension requires a private helper returning plain values or fresh slices")
			return
		}
		helpers[fn] = true
		slicesPending = slicesPending || returnsOwnedSlice(fn)
		work = append(work, callers[fn]...)
	}
	if len(helpers) == 0 {
		return
	}
	results.stage(pkg, helpers)
	if base.Errors() != 0 {
		return
	}
	// Before changing any signatures, account for all references,
	// including function values and calls in initializers. A statement
	// gives the caller a cleanup point before the next user operation.
	for _, fn := range pkg.Funcs {
		var slots map[*ir.CallExpr]bool
		if slicesPending {
			slots = sliceCancellationSites(fn, helpers)
		}
		var visit func(ir.Node, ir.Node, ir.Node)
		visit = func(n, parent, outer ir.Node) {
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && helpers[x.Func] {
				call, ok := parent.(*ir.CallExpr)
				// Owned results retain the frontend's assignment. Their
				// failure guard belongs before the first destination
				// store. Plain results have already been staged above.
				if !ok || call.Fun != x || directTarget(call) != x.Func || call.GoDefer || call.IsDDD || len(call.Init()) != 0 ||
					fn != main && !handoffWorker(fn) && !helpers[fn] {
					reject(n, "cancellable helper requires a direct call")
				} else if returnsOwnedSlice(x.Func) {
					if !slots[call] {
						reject(n, "cancellable slice result requires a fresh local assignment")
					}
					delete(slots, call)
				} else if outer == nil || statementSlot(outer, call) == nil {
					reject(n, "cancellable helper requires a direct call statement")
				}
				return
			}
			ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
				visit(child, n, parent)
				return false
			})
		}
		for _, stmt := range fn.Body {
			visit(stmt, fn, nil)
		}
	}
	if base.Errors() != 0 {
		return
	}
	pkg.OwnershipCancel = helpers
	for _, fn := range pkg.Funcs {
		if helpers[fn] {
			replaceResults(fn, 0, types.TBOOL)
			if returnsOwnedSlice(fn) {
				continue
			}
			if len(results.fields[fn]) == 0 {
				ordinaryExitResults(fn)
				ir.WithFunc(fn, func() {
					fn.Body.Append(typecheck.Stmt(ir.NewReturnStmt(fn.Endlineno, ir.Nodes{ir.NewBool(fn.Endlineno, false)})))
				})
			}
		}
	}
	if slicesPending {
		guarded := func(target *ir.Func) bool { return helpers[target] }
		for _, fn := range pkg.Funcs {
			ir.WithFunc(fn, func() { bindSliceCalls(fn, guarded) })
		}
	}
}

// Before changing the signature, require each result to be committed
// by a statement that bindSliceCalls can guard. A call hidden in a
// condition, defer or initializer has no such commit point.
func sliceCancellationSites(fn *ir.Func, helpers map[*ir.Func]bool) map[*ir.CallExpr]bool {
	var sites map[*ir.CallExpr]bool
	visitStatements(fn, func(n ir.Node) {
		var call *ir.CallExpr
		switch as := n.(type) {
		case *ir.AssignStmt:
			if !as.Def {
				return
			}
			call, _ = as.Y.(*ir.CallExpr)
		case *ir.AssignListStmt:
			call = ownedSliceTuple(as)
		}
		if call != nil && helpers[directTarget(call)] && ownedSliceCall(call) {
			if sites == nil {
				sites = make(map[*ir.CallExpr]bool)
			}
			sites[call] = true
		}
	})
	return sites
}

// Only an entry or a helper whose callers propagate cancellation
// may suspend an active application frame.
func (c *checker) canSuspend() bool {
	return len(c.workers.sites) != 0 || handoffWorker(c.fn) || typecheck.Target.OwnershipCancel[c.fn]
}

// Both result conventions use the same shutdown arm. As in
// workerGuard it runs only compiler-generated cleanup.
func (c *checker) cancellationExit(call ir.Node) ir.Nodes {
	pos := call.Pos()
	var results ir.Nodes
	if typecheck.Target.OwnershipCancel[c.fn] {
		results = c.currentResults(pos, false)
		results[len(results)-1] = ir.NewBool(pos, true)
	} else if c.fn.Type().NumResults() != 0 || !c.canSuspend() {
		reject(call, "cancellation must propagate to a scheduler entry")
		return nil
	}
	return append(c.cleanup(pos, frameExit(nil)), ir.NewReturnStmt(pos, results))
}

func (c *checker) cancelGuard(call ir.Node) ir.Node {
	pos := call.Pos()
	body := c.cancellationExit(call)
	if body == nil {
		return call
	}
	target := directTarget(call)
	var guard ir.Node
	if target.Type().NumResults() > 1 {
		x := call.(*ir.CallExpr)
		slots := c.cancelSlots[x]
		if len(slots)+1 != target.Type().NumResults() {
			reject(call, "missing scheduler result storage")
			return call
		}
		as := ir.NewAssignListStmt(pos, ir.OAS2, slices.Clone(slots), ir.Nodes{call})
		guard = c.signalGuard(as, x, target, body)
	} else {
		call.SetType(types.Types[types.TBOOL])
		guard = typecheck.Stmt(ir.NewIfStmt(pos, call, body, nil))
	}
	if c.cancellation != nil {
		c.cancellation[guard] = cancelEdge{c.fn, call, target, slices.Clone(body)}
	}
	return guard
}

// Check the final IR after cleanup insertion. An edge cannot be
// inverted, duplicated, redirected or moved to another function.
// A separate release audit checks the drops in the recorded arm.
type cancellationProof map[ir.Node]cancelEdge

type cancelEdge struct {
	caller *ir.Func
	call   ir.Node
	target *ir.Func
	body   ir.Nodes
}

func (proof cancellationProof) verify(funcs []*ir.Func, helpers map[*ir.Func]bool) bool {
	seen := make(map[ir.Node]bool)
	// A scalar guard owns the call directly. A tuple guard owns it
	// through its single assignment. Consume each permission once.
	sites := make(map[ir.Node]cancelEdge)
	stops := make(map[ir.Node]bool)
	for _, fn := range funcs {
		var invalid func(n, parent, outer ir.Node) bool
		invalid = func(n, parent, outer ir.Node) bool {
			if edge, ok := proof[n]; ok {
				if seen[n] || edge.caller != fn || !edge.valid(n, helpers) {
					return true
				}
				seen[n] = true
				site := n
				if b, ok := n.(*ir.BlockStmt); ok {
					site = b.List[0]
				}
				sites[site] = edge
				if helpers[fn] {
					stops[edge.body[len(edge.body)-1]] = true
				}
			}
			// Only the shutdown arm can stop the caller. Even a
			// recovered panic must let the caller resume.
			if ret, ok := n.(*ir.ReturnStmt); ok && helpers[fn] {
				if !cancelReturn(fn, ret, stops[ret]) {
					return true
				}
				delete(stops, ret)
			}
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC &&
				(helpers[x.Func] || x.Sym().Pkg == ir.Pkgs.Runtime && (x.Sym().Name == "ownershipSleep" || x.Sym().Name == "ownershipYield" || x.Sym().Name == "ownershipQuantum")) {
				edge, ok := sites[outer]
				delete(sites, outer)
				return !ok || edge.call != parent || edge.target != x.Func || x != x.Func.Nname
			}
			return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return invalid(child, n, parent) })
		}
		for _, stmt := range fn.Body {
			if invalid(stmt, fn, nil) {
				return false
			}
		}
	}
	return len(seen) == len(proof) && len(sites) == 0 && len(stops) == 0
}

// Only a shutdown edge can return true. Its other results must
// be inert zero values even when a named result is already initialized.
func cancelReturn(fn *ir.Func, ret *ir.ReturnStmt, stop bool) bool {
	last := fn.Type().NumResults() - 1
	if last < 0 || fn.Type().Result(last).Type != types.Types[types.TBOOL] || len(ret.Results) != last+1 || !exitFlag(ret.Results[last], stop) {
		return false
	}
	if stop {
		for i, x := range ret.Results[:last] {
			if x.Type() != fn.Type().Result(i).Type || !zeroResultOperand(x) && !(x.Type().IsSlice() && nilSlice(x)) {
				return false
			}
		}
	}
	return true
}

func (edge cancelEdge) valid(n ir.Node, helpers map[*ir.Func]bool) bool {
	if edge.target == nil || directTarget(edge.call) != edge.target {
		return false
	}
	call := edge.call.(*ir.CallExpr)
	var guard *ir.IfStmt
	switch n := n.(type) {
	case *ir.BlockStmt:
		as := checkedSignal(n)
		if returnsOwnedSlice(edge.target) {
			as = checkedSliceSignal(n)
		}
		if as == nil || as.Rhs[0] != call || !helpers[edge.target] {
			return false
		}
		guard = n.List[1].(*ir.IfStmt)
	case *ir.IfStmt:
		if n.Cond != call || len(n.Init()) != 0 || len(n.Else) != 0 || call.GoDefer || len(call.Init()) != 0 || call.Type() != types.Types[types.TBOOL] ||
			edge.target.Type().NumResults() != 1 || !helpers[edge.target] && !edge.suspension() {
			return false
		}
		guard = n
	default:
		return false
	}
	if len(guard.Body) == 0 || !slices.Equal(guard.Body, edge.body) {
		return false
	}
	ret, ok := guard.Body[len(guard.Body)-1].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 {
		return false
	}
	if helpers[edge.caller] {
		return cancelReturn(edge.caller, ret, true)
	}
	return len(ret.Results) == 0
}

func (edge cancelEdge) suspension() bool {
	call, ok := edge.call.(*ir.CallExpr)
	if !ok || directTarget(call) != edge.target || len(call.Init()) != 0 || call.GoDefer || call.IsDDD || call.Type() != types.Types[types.TBOOL] {
		return false
	}
	switch borrowRuntimeCall(call) {
	case "ownershipSleep":
		return timerWaitArgs(call)
	case "ownershipYield", "ownershipQuantum":
		return len(call.Args) == 0
	}
	return false
}
