// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"internal/abi/ownershipabi"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/ownership"
	"cmd/compile/internal/types"
)

// Keep source call edges until the compiler has checked the final loop
// bodies. A library retains its ordinary ABI. Only a consuming executable
// knows whether a call needs a cancellation result and where it can go.
func preparePollBodies(pkg *ir.Package) {
	if types.LocalPkg.Name == "main" {
		instantiatePollBodies(pkg)
		return
	}
	for _, fn := range pkg.Funcs {
		if _, ok := bodyReader[fn]; !ok || !ownership.PollSignature(fn) {
			continue
		}
		// Replaying a body must not duplicate a closure, redefine
		// package storage or depend on a generic dictionary.
		var calls []*ir.Func
		if ir.Any(fn, func(n ir.Node) bool {
			switch n.Op() {
			case ir.OCLOSURE, ir.OGO, ir.OMETHVALUE:
				return true
			}
			if x, ok := n.(*ir.Name); ok {
				switch x.Class {
				case ir.PEXTERN:
					return true
				case ir.PFUNC:
					if x.Func == nil || x.Func.Type().HasShape() {
						return true
					}
					calls = append(calls, x.Func)
				}
			}
			return false
		}) {
			continue
		}
		if pkg.OwnershipPollCalls == nil {
			pkg.OwnershipPollCalls = make(map[*ir.Func][]*ir.Func)
		}
		pkg.OwnershipPollCalls[fn] = calls
	}
}

// Start at functions without a progress proof and walk back through
// eligible callers, including forwarders in intermediate packages.
// A finite loop and a cycle of forwarding calls cannot seed this walk.
func exportPollBodies(pkg *ir.Package) map[*ir.Func]bool {
	if types.LocalPkg.Name == "main" || len(pkg.OwnershipPollCalls) == 0 {
		return nil
	}
	callers := make(map[*ir.Func][]*ir.Func)
	var blocked, work []*ir.Func
	for fn, calls := range pkg.OwnershipPollCalls {
		if fn.LSym == nil || fn.LSym.Func() == nil || !ownership.PollBody(pkg, fn) {
			continue
		}
		if fn.LSym.Func().FuncFlag&ownershipabi.FuncFlagUnbounded != 0 {
			work = append(work, fn)
		}
		for _, callee := range calls {
			// A replayable body can refer to another private helper
			// only if its checked signature can cross the boundary.
			if !types.IsExported(callee.Sym().Name) && !ownership.PollBody(pkg, callee) {
				blocked = append(blocked, fn)
			}
			callers[callee] = append(callers[callee], fn)
			if ownership.RequiresScheduler(callee) {
				work = append(work, fn)
			} else if importedPollBody(pkg, callee) {
				work = append(work, callee)
			}
		}
	}
	// An ineligible private dependency excludes its callers even
	// when a second path would otherwise request specialization.
	excluded := pollCallers(callers, blocked)
	export := pollCallers(callers, work)
	for fn := range excluded {
		delete(export, fn)
	}
	return export
}

func pollCallers(callers map[*ir.Func][]*ir.Func, work []*ir.Func) map[*ir.Func]bool {
	seen := make(map[*ir.Func]bool)
	for len(work) > 0 {
		fn := work[0]
		work = work[1:]
		if seen[fn] {
			continue
		}
		seen[fn] = true
		work = append(work, callers[fn]...)
	}
	return seen
}

func importedPollBody(pkg *ir.Package, fn *ir.Func) bool {
	if fn.Sym().Pkg == types.LocalPkg {
		return false
	}
	_, ok := importBodyReader[fn.Sym()]
	return ok && ownership.PollBody(pkg, fn)
}

// The fresh names make all references local to main. Reuse one copy
// per original, even when several paths or packages lead to it. The
// ordinary checker must derive all effects, drops and suspension edges
// anew. A missing body leaves the original linker progress check intact.
func instantiatePollBodies(pkg *ir.Package) {
	scheduled := slices.ContainsFunc(pkg.Funcs, func(fn *ir.Func) bool {
		return fn.Sym().Name == "main" && ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGO })
	})
	if !scheduled {
		return
	}
	copies := make(map[*ir.Func]*ir.Func)
	for i := 0; i < len(pkg.Funcs); i++ {
		fn := pkg.Funcs[i]
		var launch ir.Node
		ir.Visit(fn, func(n ir.Node) {
			if goCall, ok := n.(*ir.GoDeferStmt); ok && goCall.Op() == ir.OGO {
				launch = goCall.Call
			}
			call, ok := n.(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC || call.GoDefer && call != launch {
				return
			}
			x, ok := call.Fun.(*ir.Name)
			if !ok || x.Class != ir.PFUNC || x.Func == nil {
				return
			}
			// An SSA intrinsic is identified by its original symbol.
			// Replaying the Go fallback under a fresh name would turn
			// a machine operation into a call, possibly to a loop.
			// Any actual fallback call still needs a bounded target
			// in the linked worker graph.
			if ir.IsIntrinsicCall(call) || !importedPollBody(pkg, x.Func) {
				// A replayed body may reference an indirect dependency.
				// Record only its actual source edges. Each one also
				// needs a checked summary at the call site.
				if _, replayed := pkg.OwnershipPollCalls[fn]; replayed && x.Sym().Pkg != types.LocalPkg && !x.Sym().Pkg.Direct {
					pkg.OwnershipPollCalls[fn] = append(pkg.OwnershipPollCalls[fn], x.Func)
				}
				return
			}
			dst := copies[x.Func]
			if dst == nil {
				dst = ReadOwnershipTemplate(pkg, x.Func)
				copies[x.Func] = dst
				if pkg.OwnershipPollCalls == nil {
					pkg.OwnershipPollCalls = make(map[*ir.Func][]*ir.Func)
				}
				pkg.OwnershipPollCalls[dst] = nil
			}
			call.Fun = dst.Nname
		})
	}
}
