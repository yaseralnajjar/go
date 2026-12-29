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

// A checked function can report an escaping panic with one extra bool
// or a nil owner. The only supported observation of the panic value is
// a nil comparison at handler entry. Retain the first uncovered site.
type unwindPlan map[*ir.Func]ir.Node

// A checked fresh owner is non-nil. A checked function can therefore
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
// already registered handler. A deferred invocation needs a
// handler in its own frame. A new goroutine cannot use the caller's
// handler. An unknown or unprotected caller prevents speculation.
//
// Keep other functions unchanged. Ordinary SSA may prove the operation
// safe at every use. Otherwise the linker's panic check still rejects it.
func protectedHelpers(pkg *ir.Package, handlers recoverySites, local map[*ir.Func]bool, recursive recursionPlan) map[*ir.Func]bool {
	allowed := make(map[*ir.Func]bool)
	for _, fn := range pkg.Funcs {
		if m, cyclic := recursive[fn]; cyclic && m.param == nil {
			continue
		}
		if local[fn] && privateHelper(fn) && (pkg.OwnershipSummaries[fn].Result == 0 || sliceSignal(fn)) {
			allowed[fn] = true
		}
	}
	var roots []*ir.Func
	edges := make(map[*ir.Func][]*ir.Func)
	staged := make(map[*ir.CallExpr]bool)
	for _, caller := range pkg.Funcs {
		protected := false
		for _, stmt := range caller.Body {
			if handlers.source[stmt] {
				protected = true
				continue
			}
			var visit func(ir.Node, ir.Node, ir.Node) bool
			visit = func(n, parent, outer ir.Node) bool {
				site := n
				if loop, ok := n.(*ir.ForStmt); ok && loop.Cond != nil {
					site = loopTest(loop)
				}
				_, calls := valueCalls(site)
				for _, slot := range calls {
					staged[(*slot).(*ir.CallExpr)] = true
				}
				if name, ok := n.(*ir.Name); ok && name.Class == ir.PFUNC && allowed[name.Func] {
					fn := name.Func
					call, direct := parent.(*ir.CallExpr)
					d, _ := outer.(*ir.GoDeferStmt)
					deferred := protected && d != nil && d.Op() == ir.ODEFER && d.Call == parent
					if !direct || call.Fun != name || directTarget(call) != fn || call.GoDefer && !deferred {
						delete(allowed, fn)
						return false
					}
					if fn.Type().NumResults() != 0 && !staged[call] && !resultSite(fn, outer, call) {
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
	if len(call.Init()) == 0 && statementSlot(parent, call) != nil {
		return true
	}
	if fn.Type().NumResults() > 1 {
		// noder stages the tuple in an assignment attached to the first
		// result. checkResultTemps checks all destinations before lowering.
		as, ok := parent.(*ir.AssignListStmt)
		return ok && as.Op() == ir.OAS2FUNC && as.Def && len(as.Rhs) == 1 && as.Rhs[0] == call && len(call.Init()) == 0
	}
	if plainResult(fn.Type().Result(0).Type) {
		if as, ok := parent.(*ir.AssignListStmt); ok && pointerAssignment(as) {
			return slices.Contains(as.Rhs, ir.Node(call)) && len(call.Init()) == 0
		}
		return false
	}
	switch as := parent.(type) {
	case *ir.AssignStmt:
		return as.Y == call && as.X.Op() == ir.ONAME
	case *ir.AssignListStmt:
		return as.Op() == ir.OAS2 && slices.Contains(as.Rhs, ir.Node(call))
	}
	return false
}

// The text and identity of a checked static error both refer to
// immutable program data. Neither has a drop obligation on failure.
// Verify the source interface before lowering and the exact pair
// afterwards, independently of the trailing failure bit.
func staticErrorSignal(fn *ir.Func, fact ir.OwnershipSummary) bool {
	sig := fn.Type()
	if !fact.ErrorResult || fact.Result != 0 || fact.CountParam != 0 || fact.ElementsOnly ||
		sig.Recv() != nil || sig.IsVariadic() || fn.Wrapper() || fn.OClosure != nil {
		return false
	}
	if errorSignature(sig) || socketResult(sig) {
		return true
	}
	fields := sig.Results()
	if fact.Unwinds {
		if !failureBit(sig) {
			return false
		}
		fields = fields[:len(fields)-1]
	}
	prefix := errorPrefix(fields, true)
	if fact.StaticStatus && fn.Sym().Pkg == types.LocalPkg && !types.IsExported(fn.Sym().Name) {
		return prefix != nil && !slices.ContainsFunc(prefix, func(f *types.Field) bool { return !copyResult(f.Type) })
	}
	return plainPrefix(prefix)
}

func errorSignal(fn *ir.Func) bool {
	return staticErrorSignal(fn, typecheck.Target.OwnershipSummaries[fn])
}

// An exported failure edge can cross package boundaries only through
// direct calls with checked summaries. Pointer-free results carry no aliases,
// so normal argument loans can end on either return edge. Require
// owner factories to take only pointer-free arguments.
func exportedSignal(fn *ir.Func, fact ir.OwnershipSummary) bool {
	sig := fn.Type()
	if !types.IsExported(fn.Sym().Name) || fn.Sym().Linkname != "" || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() {
		return false
	}
	values := plainResults(sig)
	if fact.ErrorResult {
		values = staticErrorSignal(fn, fact)
	}
	if !values && (!freshPointerType(sig) || sig.Result(0).Sym != nil) {
		return false
	}
	for _, p := range sig.Params() {
		if !plainResult(p.Type) && !(values && borrowFormal(p)) {
			return false
		}
	}
	return true
}

func privateHelper(fn *ir.Func) bool {
	t := fn.Type()
	if t.IsVariadic() || fn.Sym().Linkname != "" || fn.IsPackageInit() || handoffWorker(fn) ||
		types.LocalPkg.Name == "main" && fn.Sym().Name == "main" {
		return false
	}
	if t.HasShape() {
		return recoveryShape(fn) && (scalarResults(t) || scalarFactory(fn) || sliceSignal(fn) || errorSignal(fn))
	}
	return concreteBody(fn) && !types.IsExported(fn.Sym().Name) &&
		(freshPointerType(t) || plainResults(t) || sliceSignal(fn) || errorSignal(fn))
}

// Choose entry requirements before propagating failures. An input
// excluded by a verified precondition cannot raise a fault. Preserve
// the original checks where a caller may observe a recovered panic.
func planExits(pkg *ir.Package, handlers recoverySites, local map[*ir.Func]bool, recursive recursionPlan) (writerPlan, unwindPlan) {
	var protected map[*ir.Func]bool
	if len(handlers.entries) != 0 {
		protected = protectedHelpers(pkg, handlers, local, recursive)
	}
	forwardPrefixes(pkg, local, protected)
	writers := planWriters(pkg)
	return writers, planUnwind(pkg, handlers, local, recursive, writers, protected)
}

// Propagate faults along unprotected return edges until no new frame
// needs a signal. An unconditional recovery handler cuts those edges.
// Each function joins the worklist at most once, even in a cycle.
func planUnwind(pkg *ir.Package, handlers recoverySites, local map[*ir.Func]bool, recursive recursionPlan, writers writerPlan, implicit map[*ir.Func]bool) unwindPlan {
	// Import the obligation even if the only reference takes the
	// address of the function. verify must see every indirect use.
	signals := make(unwindPlan)
	for fn, fact := range pkg.OwnershipSummaries {
		if !local[fn] && fact.Unwinds {
			signals[fn] = fn.Nname
		}
	}
	boundary := func(fn *ir.Func) bool {
		return types.LocalPkg.Name != "main" && concreteBody(fn) && validSignal(fn, pkg.OwnershipSummaries[fn])
	}
	if len(handlers.entries) == 0 && len(signals) == 0 && !slices.ContainsFunc(pkg.Funcs, boundary) {
		return nil
	}
	type edge struct {
		caller *ir.Func
		site   ir.Node
	}
	callers := make(map[*ir.Func][]edge)
	called := make(map[*ir.Func]bool)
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
		if boundary(fn) && pkg.OwnershipSummaries[fn].MinLength == 0 && pkg.OwnershipSummaries[fn].Stride == 0 {
			if site := entryFault(fn, writers[fn]); site != nil {
				mark(fn, site)
			}
		}
		protected := false
		for _, stmt := range fn.Body {
			if handlers.source[stmt] {
				protected = true
				continue
			}
			ir.Visit(stmt, func(n ir.Node) {
				target := directTarget(n)
				if !protected && !local[target] && signals[target] != nil {
					mark(fn, n)
				}
				if local[target] {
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
		if !boundary(fn) && (!called[fn] || !privateHelper(fn)) {
			at := signals[fn]
			if at.Op() == ir.OPANIC {
				reject(at, "panic requires an earlier unconditional recovery handler here or in a checked caller of a private helper returning no result, pointer-free values or a fresh owner")
			} else {
				reject(at, "call to panicking helper requires an earlier unconditional recovery handler here or in a checked caller of a private helper returning no result, pointer-free values or a fresh owner")
			}
		}
	}
	return signals
}

func (signals unwindPlan) declare(pkg *ir.Package, checked []*ir.Func) {
	if len(signals) == 0 {
		return
	}
	// The public signature in unified IR remains the source signature.
	// Restore the checked ABI only after type checking the caller. An
	// imported declaration has no local result variables to allocate.
	for fn, fact := range pkg.OwnershipSummaries {
		if fact.Unwinds && !signals.owner(fn) {
			replaceResults(fn, 0, types.TBOOL)
		}
	}
	for _, fn := range pkg.Funcs {
		if signals[fn] == nil {
			continue
		}
		fact := pkg.OwnershipSummaries[fn]
		if (fact.Result != 0 || fact.ErrorResult) && !sliceSignal(fn) && !staticErrorSignal(fn, fact) || fact.MinLength != 0 || fact.Stride != 0 || fact.Frozen {
			reject(fn, "failure propagation conflicts with the function ownership contract")
			continue
		}
		fact.Unwinds = true
		saveSummary(pkg, fn, fact)
		if !signals.owner(fn) {
			replaceResults(fn, 0, types.TBOOL)
		}
	}
	// Adapt call sites only after all callee signatures are final.
	for callee := range signals {
		if returnsOwnedSlice(callee) && base.Errors() == 0 {
			for _, fn := range checked {
				ir.WithFunc(fn, func() { bindSliceCalls(fn, signals.value) })
			}
			break
		}
	}
}

// verify checks every reference after lowering, including generated calls
// and hidden operands. Each call supplies the condition of an unwind
// check, a guarded value, a guarded acquisition or a checked defer
// group. No go, defer or function value can discard the signal.
func (signals unwindPlan) verify(funcs []*ir.Func, handlers recoverySites) {
	if len(handlers.entries) == 0 && len(signals) == 0 {
		return
	}
	deferred := make(map[*ir.LogicalExpr]bool)
	guarded := make(map[*ir.AssignStmt]bool)
	values := make(map[*ir.AssignListStmt]bool)
	var visit func(n, parent, grandparent ir.Node) bool
	visit = func(n, parent, grandparent ir.Node) bool {
		handlers.observations.bind(n)
		block, _ := n.(*ir.BlockStmt)
		if forward, ok := handlers.groups[block]; ok {
			if !signals.checkDeferred(block, forward, handlers.entries, deferred) {
				reject(block, "invalid recovery group")
			}
			delete(handlers.groups, block)
		} else if block != nil && len(block.List) == 2 {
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
		if handlers.source[n] {
			reject(n, "incomplete recovery handler lowering")
		}
		if name, ok := n.(*ir.Name); ok && name.Class == ir.PFUNC && signals[name.Func] != nil {
			call, _ := parent.(*ir.CallExpr)
			if signals.value(name.Func) {
				as, _ := grandparent.(*ir.AssignListStmt)
				if !values[as] || call == nil || as.Rhs[0] != call || call.Fun != name || name != name.Func.Nname {
					reject(name, "panicking helper requires a checked value use")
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
			if update, ok := grandparent.(*ir.LogicalExpr); ok && deferred[update] && update.X == call {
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
		if loop, ok := signals[fn].(*ir.RangeStmt); ok {
			if !signals.checkDrain(fn, loop, deferred) {
				reject(loop, "invalid failure propagation in deferred loop")
			}
		}
		for _, stmt := range fn.Body {
			visit(stmt, fn, nil)
		}
	}
	for block := range handlers.groups {
		reject(block, "missing recovery group")
	}
}
