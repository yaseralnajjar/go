// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A private helper can report an escaping panic with one extra bool
// or a nil owner. The only supported observation of the panic value is
// the non-nil test in recoveryHandlers. Retain the first uncovered site.
type unwindPlan map[*ir.Func]ir.Node

// A checked fresh owner is non-nil. A private helper can therefore
// signal failure with nil without changing the successful call ABI.
func (signals unwindPlan) owner(fn *ir.Func) bool {
	return signals[fn] != nil && freshPointerType(fn.Type())
}

func directTarget(n ir.Node) *ir.Func {
	if call, ok := n.(*ir.CallExpr); ok && call.Op() == ir.OCALLFUNC {
		if name, ok := call.Fun.(*ir.Name); ok && name.Class == ir.PFUNC {
			return name.Func
		}
	}
	return nil
}

// A private helper can forward a fault if all its call paths reach an
// already registered handler. A deferred invocation or a new goroutine
// cannot use the caller's return edge. An unknown or unprotected caller
// prevents speculation, even when a different caller could recover.
//
// Keep other functions unchanged. Ordinary SSA may prove the operation
// safe at every use. Otherwise the linker's panic check still rejects it.
func protectedHelpers(pkg *ir.Package, handlers recoverySites, local map[*ir.Func]bool, recursive recursionPlan) map[*ir.Func]bool {
	allowed := make(map[*ir.Func]bool)
	for _, fn := range pkg.Funcs {
		if guarded, cyclic := recursive[fn]; cyclic && !guarded {
			continue
		}
		if local[fn] && privateHelper(fn) && pkg.OwnershipSummaries[fn].Result == 0 {
			allowed[fn] = true
		}
	}
	var roots []*ir.Func
	edges := make(map[*ir.Func][]*ir.Func)
	for _, caller := range pkg.Funcs {
		protected := false
		for _, stmt := range caller.Body {
			if handlers[stmt] {
				protected = true
				continue
			}
			var visit func(ir.Node, ir.Node, ir.Node) bool
			visit = func(n, parent, outer ir.Node) bool {
				if name, ok := n.(*ir.Name); ok && name.Class == ir.PFUNC && allowed[name.Func] {
					fn := name.Func
					call, direct := parent.(*ir.CallExpr)
					if !direct || call.Fun != name || directTarget(call) != fn || call.GoDefer {
						delete(allowed, fn)
						return false
					}
					if fn.Type().NumResults() != 0 && !resultSite(fn, outer, call) {
						delete(allowed, fn)
						return false
					}
					if protected {
						roots = append(roots, fn)
					} else {
						edges[caller] = append(edges[caller], fn)
					}
				}
				return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n, parent) })
			}
			visit(stmt, caller, nil)
		}
	}
	return protectedSet(roots, allowed, edges)
}

// A helper must be reachable from an actual handler, and every path to
// it must be protected. The first walk excludes disconnected cycles.
// The second removes nodes also reachable from an unprotected caller.
// Both walks traverse only calls made before a handler is registered.
func protectedSet(roots []*ir.Func, allowed map[*ir.Func]bool, edges map[*ir.Func][]*ir.Func) map[*ir.Func]bool {
	safe := make(map[*ir.Func]bool)
	for len(roots) != 0 {
		fn := roots[len(roots)-1]
		roots = roots[:len(roots)-1]
		if !safe[fn] && allowed[fn] {
			safe[fn] = true
			roots = append(roots, edges[fn]...)
		}
	}

	var work []*ir.Func
	for fn := range edges {
		if !safe[fn] {
			work = append(work, fn)
		}
	}
	for len(work) != 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		for _, child := range edges[fn] {
			if safe[child] {
				delete(safe, child)
				work = append(work, child)
			}
		}
	}
	return safe
}

// A fallible result needs a slot that can be tested before commitment.
// The lowering and its verifier separately check the actual destination.
func resultSite(fn *ir.Func, parent ir.Node, call *ir.CallExpr) bool {
	if len(call.Init()) == 0 && discardedResult(parent, call) {
		return true
	}
	if fn.Type().NumResults() > 1 {
		// noder stages the tuple in an assignment attached to the first
		// result. checkResultTemps checks all destinations before lowering.
		as, ok := parent.(*ir.AssignListStmt)
		return ok && as.Op() == ir.OAS2FUNC && as.Def && len(as.Rhs) == 1 && as.Rhs[0] == call && len(call.Init()) == 0
	}
	if scalar(fn.Type().Result(0).Type) {
		if as, ok := parent.(*ir.AssignListStmt); ok && pointerAssignment(as) {
			return slices.Contains(as.Rhs, ir.Node(call)) && len(call.Init()) == 0
		}
		slot := valueOperand(parent)
		return slot != nil && *slot == call && len(call.Init()) == 0 || slices.Contains(parallelValues(parent), ir.Node(call))
	}
	switch as := parent.(type) {
	case *ir.AssignStmt:
		return as.Y == call && as.X.Op() == ir.ONAME
	case *ir.AssignListStmt:
		return as.Op() == ir.OAS2 && slices.Contains(as.Rhs, ir.Node(call))
	}
	return false
}

func privateHelper(fn *ir.Func) bool {
	t := fn.Type()
	if !concreteBody(fn) || t.IsVariadic() || types.IsExported(fn.Sym().Name) ||
		fn.Sym().Linkname != "" || fn.IsPackageInit() || handoffWorker(fn) ||
		types.LocalPkg.Name == "main" && fn.Sym().Name == "main" {
		return false
	}
	return freshPointerType(t) || scalarResults(t)
}

// Propagate faults along unprotected return edges until no new frame
// needs a signal. An unconditional recovery handler cuts those edges.
// Each function joins the worklist at most once, even in a cycle.
func planUnwind(pkg *ir.Package, handlers recoverySites, local map[*ir.Func]bool, recursive recursionPlan) unwindPlan {
	if len(handlers) == 0 {
		return nil // localPanic will reject any panic
	}
	type edge struct {
		caller *ir.Func
		site   ir.Node
	}
	callers := make(map[*ir.Func][]edge)
	called := make(map[*ir.Func]bool)
	implicit := protectedHelpers(pkg, handlers, local, recursive)
	signals := make(unwindPlan)
	var work []*ir.Func
	mark := func(fn *ir.Func, at ir.Node) {
		if signals[fn] == nil {
			signals[fn] = at
			work = append(work, fn)
		}
	}
	for _, fn := range pkg.Funcs {
		if !local[fn] {
			continue
		}
		protected := false
		for _, stmt := range fn.Body {
			if handlers[stmt] {
				protected = true
				continue
			}
			ir.Visit(stmt, func(n ir.Node) {
				if target := directTarget(n); local[target] {
					called[target] = true
					if !protected {
						callers[target] = append(callers[target], edge{fn, n})
					}
				}
				if !protected && signals[fn] == nil && (n.Op() == ir.OPANIC || implicit[fn] && implicitFault(n)) {
					mark(fn, n)
				}
			})
		}
	}
	for len(work) != 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		for _, e := range callers[fn] {
			mark(e.caller, e.site)
		}
	}
	if len(signals) == 0 {
		return nil
	}
	for _, fn := range pkg.Funcs {
		if signals[fn] == nil {
			continue
		}
		if _, cyclic := recursive[fn]; cyclic && !implicit[fn] {
			reject(fn, "panicking helper cannot be recursive without guarded descent and protected callers")
			continue
		}
		if !called[fn] || !privateHelper(fn) {
			at := signals[fn]
			if at.Op() == ir.OPANIC {
				reject(at, "panic requires an earlier unconditional recovery handler here or in a checked caller of a private helper returning no result, scalar values or a fresh owner")
			} else {
				reject(at, "call to panicking helper requires an earlier unconditional recovery handler here or in a checked caller of a private helper returning no result, scalar values or a fresh owner")
			}
		}
	}
	return signals
}

func (signals unwindPlan) declare(pkg *ir.Package) {
	if len(signals) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		if signals[fn] == nil {
			continue
		}
		if signals.owner(fn) {
			saveSummary(pkg, fn, ir.OwnershipSummary{Unwinds: true})
			continue
		}
		// Follow ir.Func.DeclareParams without rebuilding parameter names
		// already referenced by the typed body.
		pos := fn.Pos()
		results := fn.Type().Results()
		out := ir.NewNameAt(pos, fn.Sym().Pkg.LookupNum("~r", len(results)), types.Types[types.TBOOL])
		out.Class, out.Curfn = ir.PPARAMOUT, fn
		result := types.NewField(pos, nil, out.Type())
		result.Nname = out
		params := fn.Type().Params()
		fn.Dcl = slices.Insert(fn.Dcl, len(params)+len(results), out)
		fn.Nname.SetType(types.NewSignature(nil, params, append(slices.Clone(results), result)))
		saveSummary(pkg, fn, ir.OwnershipSummary{Unwinds: true})
	}
}

// verify checks every reference after lowering, including generated calls
// and hidden operands. Each call supplies the condition of an unwind
// check, a guarded scalar result or a guarded acquisition. No go, defer
// or function value can discard the signal.
func (signals unwindPlan) verify(funcs []*ir.Func, handlers recoverySites) {
	if len(handlers) == 0 {
		return
	}
	guarded := make(map[*ir.AssignStmt]bool)
	values := make(map[*ir.AssignListStmt]bool)
	var visit func(n, parent, grandparent ir.Node) bool
	visit = func(n, parent, grandparent ir.Node) bool {
		if block, ok := n.(*ir.BlockStmt); ok && len(block.List) == 2 {
			if as := signals.checkedValue(block); as != nil {
				values[as] = true
			}
			as, _ := block.List[0].(*ir.AssignStmt)
			if as != nil && signals.owner(directTarget(as.Y)) && checkedAcquisition(block) {
				guarded[as] = true
			}
		}
		// Capturing handlers now have explicit pointer parameters. No
		// reference to their original closure or defer may survive.
		if handlers[n] {
			reject(n, "incomplete recovery handler lowering")
		}
		if name, ok := n.(*ir.Name); ok && name.Class == ir.PFUNC && signals[name.Func] != nil {
			call, _ := parent.(*ir.CallExpr)
			if signals.value(name.Func) {
				as, _ := grandparent.(*ir.AssignListStmt)
				if !values[as] || call == nil || as.Rhs[0] != call || call.Fun != name || name != name.Func.Nname {
					reject(name, "panicking scalar helper requires a checked assignment or return")
				}
				return false
			}
			if signals.owner(name.Func) {
				as, _ := grandparent.(*ir.AssignStmt)
				if name != name.Func.Nname || call == nil || call.Fun != name || call.GoDefer || as == nil || as.Y != call || !guarded[as] {
					reject(name, "panicking owner factory requires a checked assignment")
				}
				return false
			}
			guard, _ := grandparent.(*ir.IfStmt)
			if name != name.Func.Nname || call == nil || call.Fun != name || call.GoDefer ||
				call.Op() != ir.OCALLFUNC || call.Type() != types.Types[types.TBOOL] ||
				guard == nil || guard.Cond != call || len(guard.Else) != 0 ||
				len(guard.Body) == 0 || guard.Body[len(guard.Body)-1].Op() != ir.ORETURN {
				reject(parent, "panicking helper requires a direct checked call")
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n, parent) })
	}
	for _, fn := range funcs {
		for _, stmt := range fn.Body {
			visit(stmt, fn, nil)
		}
	}
}
