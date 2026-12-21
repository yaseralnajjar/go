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

// A scheduled sleep can return because main exited. Returning normally
// from a helper would resume user code. Carry that distinction back to
// the scheduler entry, dropping the live owners of each intervening
// frame. Unlike Goexit, process shutdown must not run user defers.
func planCancellation(pkg *ir.Package, results *cancelResults) {
	if base.Ctxt.Pkgpath != "main" || types.PkgMap()["time"] == nil {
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
	callers := make(map[*ir.Func][]*ir.Func)
	var work []*ir.Func
	for _, fn := range pkg.Funcs {
		ir.Visit(fn, func(n ir.Node) {
			target := directTarget(n)
			if sleepFunction(target) {
				work = append(work, fn)
			} else if target != nil && target.Sym().Pkg == types.LocalPkg {
				callers[target] = append(callers[target], fn)
			}
		})
	}
	helpers := make(map[*ir.Func]bool)
	for len(work) > 0 {
		fn := work[0]
		work = work[1:]
		if fn == main || handoffWorker(fn) || helpers[fn] {
			continue
		}
		if !privateHelper(fn) || !scalarResults(fn.Type()) || !concreteBody(fn) {
			reject(fn, "scheduled time.Sleep requires a private helper with scalar results")
			return
		}
		helpers[fn] = true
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
		var visit func(ir.Node, ir.Node, ir.Node)
		visit = func(n, parent, outer ir.Node) {
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && helpers[x.Func] {
				call, ok := parent.(*ir.CallExpr)
				if !ok || call.Fun != x || directTarget(call) != x.Func || call.GoDefer || call.IsDDD || len(call.Init()) != 0 ||
					outer == nil || statementSlot(outer, call) == nil || fn != main && !handoffWorker(fn) && !helpers[fn] {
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
			if len(results.fields[fn]) != 0 {
				ir.WithFunc(fn, func() { lowerCancelReturns(fn, results.fields[fn]) })
			}
			replaceResults(fn, 0, types.TBOOL)
			ordinaryExitResults(fn)
			ir.WithFunc(fn, func() {
				fn.Body.Append(typecheck.Stmt(ir.NewReturnStmt(fn.Endlineno, ir.Nodes{ir.NewBool(fn.Endlineno, false)})))
			})
		}
	}
}

// This guard is emitted after checking the original arguments. As in
// workerGuard, the shutdown arm contains only compiler-generated cleanup.
func (c *checker) cancelGuard(call ir.Node) ir.Node {
	pos := call.Pos()
	var results ir.Nodes
	if typecheck.Target.OwnershipCancel[c.fn] {
		results = ir.Nodes{ir.NewBool(pos, true)}
	} else if c.fn.Type().NumResults() != 0 || len(c.workers.sites) == 0 && !handoffWorker(c.fn) {
		reject(call, "cancellation must propagate to a scheduler entry")
		return call
	}
	body := append(c.cleanup(pos, frameExit(nil)), ir.NewReturnStmt(pos, results))
	guard := ir.NewIfStmt(pos, call, body, nil)
	typecheck.Stmt(guard)
	if c.cancellation != nil {
		c.cancellation[guard] = cancelEdge{c.fn, call, directTarget(call), slices.Clone(guard.Body)}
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
	for _, fn := range funcs {
		var invalid func(n, parent, outer ir.Node) bool
		invalid = func(n, parent, outer ir.Node) bool {
			if edge, ok := proof[n]; ok {
				if seen[n] || edge.caller != fn || !edge.valid(n, helpers) {
					return true
				}
				seen[n] = true
			}
			// Only the shutdown arm can stop the caller. Even a
			// recovered panic must let the caller resume.
			if ret, ok := n.(*ir.ReturnStmt); ok && helpers[fn] && !exitResult(ret, seen[parent]) {
				return true
			}
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC &&
				(helpers[x.Func] || x.Sym().Pkg == ir.Pkgs.Runtime && (x.Sym().Name == "ownershipSleep" || x.Sym().Name == "ownershipYield")) {
				edge, ok := proof[outer]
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
	return len(seen) == len(proof)
}

func (edge cancelEdge) valid(n ir.Node, helpers map[*ir.Func]bool) bool {
	guard, ok := n.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || guard.Cond != edge.call || len(guard.Body) == 0 ||
		!slices.Equal(guard.Body, edge.body) || edge.target == nil || directTarget(edge.call) != edge.target {
		return false
	}
	call := edge.call.(*ir.CallExpr)
	if call.GoDefer || len(call.Init()) != 0 || call.Type() != types.Types[types.TBOOL] ||
		!helpers[edge.target] && !edge.suspension() {
		return false
	}
	ret, ok := guard.Body[len(guard.Body)-1].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 {
		return false
	}
	if helpers[edge.caller] {
		return exitResult(ret, true)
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
		return len(call.Args) == 1 && call.Args[0].Type() == types.Types[types.TINT64]
	case "ownershipYield":
		return len(call.Args) == 0
	}
	return false
}
