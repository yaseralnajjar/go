// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// cancellationSources gathers the callers of each suspension from the
// same graph. Sleep always requires a cancellation edge. For polls,
// find the part of the local call graph where an extra
// cancellation result can reach a scheduler entry. A function shared
// with an initializer, defer, indirect call or unsupported caller must
// retain its original signature. The linker still requires every loop
// in such a function to make progress independently.
func cancellationSources(pkg *ir.Package, main *ir.Func, waits contextSignals) (map[*ir.Func][]*ir.Func, []*ir.Func) {
	poll := ir.Any(main, func(n ir.Node) bool {
		launch, ok := n.(*ir.GoDeferStmt)
		return ok && launch.Op() == ir.OGO && handoffWorker(directTarget(launch.Call))
	})
	var roots, entries, blocked []*ir.Func
	callers := make(map[*ir.Func][]*ir.Func)
	calls := make(map[*ir.Func][]*ir.Func)
	for _, fn := range pkg.Funcs {
		if len(waits[fn]) != 0 {
			roots = append(roots, fn)
		}
		if poll && (fn == main || handoffWorker(fn)) {
			entries = append(entries, fn)
		} else if poll && (!concreteBody(fn) || !privateHelper(fn) || !scalarResults(fn.Type()) && !sliceSignal(fn)) {
			blocked = append(blocked, fn)
		}

		// Use exactly the same operand and temporary rules as staging.
		// A reference outside these sites rules out changing the ABI.
		sites := make(map[*ir.CallExpr]bool)
		if poll {
			var scope lexicalScope
			scope.walk(fn.Body, func(stmt ir.Node, _ *lexicalScope) {
				direct, nested, _ := cancellationOperands(fn, stmt)
				if direct != nil {
					sites[direct] = true
				}
				for _, call := range nested {
					sites[call] = true
				}
			})
		}
		var visit func(ir.Node, ir.Node)
		visit = func(n, parent ir.Node) {
			if target := directTarget(n); RequiresScheduler(target) {
				roots = append(roots, fn)
			} else if target != nil && target.Sym().Pkg == types.LocalPkg {
				callers[target] = append(callers[target], fn)
			}
			if x, ok := n.(*ir.Name); poll && ok && x.Class == ir.PFUNC && x.Func != nil && x.Sym().Pkg == types.LocalPkg && x.Func != main && !handoffWorker(x.Func) {
				call, _ := parent.(*ir.CallExpr)
				if !sites[call] || call.Fun != x {
					blocked = append(blocked, x.Func)
				} else {
					calls[fn] = append(calls[fn], x.Func)
				}
			}
			ir.DoChildrenWithHidden(n, func(child ir.Node) bool { visit(child, n); return false })
		}
		for _, stmt := range fn.Body {
			visit(stmt, fn)
		}
	}

	// A caller that cannot handle cancellation also disqualifies its
	// callees. Visit this closure before walking the scheduler roots.
	seen := make(map[*ir.Func]bool)
	walk := func(work []*ir.Func, eligible bool) {
		for len(work) > 0 {
			fn := work[0]
			work = work[1:]
			if seen[fn] {
				continue
			}
			seen[fn] = true
			work = append(work, calls[fn]...)
			if eligible && fn != main && !handoffWorker(fn) && (len(quantumLoops(fn)) != 0 || ir.Any(fn, func(n ir.Node) bool {
				loop, ok := n.(*ir.ForStmt)
				return ok && !LoopProgress(fn, loop)
			})) {
				roots = append(roots, fn)
			}
		}
	}
	walk(blocked, false)
	walk(entries, true)
	return callers, roots
}

// PollSignature matches the scalar result convention used to pass
// cancellation through direct helpers. Parameter loans are inferred
// again for each local copy.
func PollSignature(fn *ir.Func) bool {
	sig := fn.Type()
	return !fn.IsPackageInit() && fn.Sym().Linkname == "" && fn.OClosure == nil && !fn.Wrapper() && !fn.Dupok() &&
		sig.Recv() == nil && !sig.IsVariadic() && !sig.HasShape() && scalarResults(sig)
}

// PollBody requires the ordinary checked calling convention on both
// sides of the package boundary. A template or a fault-propagating
// function has a separate convention.
func PollBody(pkg *ir.Package, fn *ir.Func) bool {
	fact, ok := pkg.OwnershipSummaries[fn]
	return ok && !pkg.OwnershipTemplates[fn] && fact.Result == 0 && !fact.Unwinds &&
		!fact.ErrorResult && !fact.Frozen && !fact.AppendWriter && PollSignature(fn)
}

// RequiresScheduler reports a call whose ordinary implementation blocks
// the scheduler thread. Both the direct and scheduled conventions are
// checked by the linker.
func RequiresScheduler(fn *ir.Func) bool {
	return sleepFunction(fn) && sleepSignature(fn) || afterFunction(fn) && afterSignature(fn) || newTimerFunction(fn) || callbackTimer(fn)
}
