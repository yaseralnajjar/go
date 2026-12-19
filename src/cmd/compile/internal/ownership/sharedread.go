// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A borrowSite identifies one use of a pointer as a call argument.
// A shared loan also requires a read-only proof. An exclusive entry
// loan can allow a write, subject to the usual argument overlap check.
type borrowSite struct {
	call  *ir.CallExpr
	name  *ir.Name
	index int
}

// Limit these loans to immediate calls with no returned reference.
// Retaining a pointer in a result, a deferred call or a worker requires a
// different lifetime proof.
func immediateCall(x *ir.Name, parent ir.Node) *ir.CallExpr {
	call, ok := parent.(*ir.CallExpr)
	if !ok || x.Type() == nil || !pointer(x.Type()) || call.Op() != ir.OCALLFUNC || call.GoDefer ||
		call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 || len(call.Init()) != 0 ||
		call.Fun == nil || call.Fun.Type() == nil || call.Fun.Type().Kind() != types.TFUNC || !plainResults(call.Fun.Type()) || !slices.Contains(call.Args, ir.Node(x)) {
		return nil
	}
	switch fn := call.Fun.(type) {
	case *ir.Name:
		if fn.Class != ir.PFUNC {
			return nil
		}
	case *ir.SelectorExpr:
		if fn.Op() != ir.OMETHEXPR {
			return nil
		}
	default:
		return nil
	}
	return call
}

// The same name may appear in several argument positions with different
// effects. Require a proof at every position, including the receiver.
func addBorrowSites(sites map[borrowSite]bool, call *ir.CallExpr, x *ir.Name) map[borrowSite]bool {
	if sites == nil {
		sites = make(map[borrowSite]bool)
	}
	for i, a := range call.Args {
		if a != x {
			continue
		}
		key := borrowSite{call, x, i}
		if sites[key] {
			break
		} // already recorded every occurrence in this call
		sites[key] = true
	}
	return sites
}

type argumentProof struct {
	target *ir.Func
	formal *ir.Name // nil for an imported summary
}

// Record evidence only on the normal checked borrow paths. Skipped
// arguments, unknown callees and transfers cannot discharge a loan.
func (e *effects) bindBorrow(call *ir.CallExpr, fn *ir.Func, i int, arg argument, joined bool) {
	if !joined && len(e.required) == 0 && len(e.entryArgs) == 0 {
		return
	}
	x, ok := arg.at.(*ir.Name)
	if !ok {
		return
	}
	key := borrowSite{call, x, i}
	if e.entryArgs[key] {
		if arg.root != x {
			return
		}
	} else {
		if arg.param == nil && !arg.readOnly {
			return
		}
		if !e.required[key] && (!joined || immediateCall(x, call) == nil) {
			return
		}
	}
	if e.bindings == nil {
		e.bindings = make(map[borrowSite]argumentProof)
	}
	e.bindings[key] = argumentProof{fn, arg.param}
}

// Recheck the binding after lowering, including the receiver at position
// zero. A missing proof or a changed callee cannot authorize a borrow.
func (s borrowSite) bound(proof argumentProof) bool {
	fn := proof.target
	if fn == nil || s.index < 0 || s.index >= len(s.call.Args) || s.call.Args[s.index] != s.name || immediateCall(s.name, s.call) == nil {
		return false
	}
	if sel, ok := s.call.Fun.(*ir.SelectorExpr); ok {
		if sel.Selection == nil || ir.MethodExprName(sel) != fn.Nname {
			return false
		}
	} else if directTarget(s.call) != fn {
		return false
	}
	params := fn.Type().RecvParams()
	if s.index >= len(params) || len(params) != len(s.call.Args) || !types.Identical(params[s.index].Type, s.name.Type()) {
		return false
	}
	if p := proof.formal; p != nil {
		return params[s.index].Nname == p && p.Class == ir.PPARAM && p.Curfn == fn
	}
	_, ok := typecheck.Target.OwnershipSummaries[fn]
	return ok
}

func (s borrowSite) readOnly(proof argumentProof, writes map[*ir.Name]bool) bool {
	if !s.bound(proof) {
		return false
	}
	if proof.formal != nil {
		return !writes[proof.formal]
	}
	return readsParam(typecheck.Target.OwnershipSummaries[proof.target].ReadOnly, s.index)
}

// For a pointer chosen on different control-flow paths, a write may
// affect just one origin. Resolve all occurrences at each call and let
// the backward audit decide whether any of them overlap a live loan.
func (e *effects) sharedArguments(writes map[*ir.Name]bool) callReads {
	return func(call *ir.CallExpr, x *ir.Name) bool {
		for i, a := range call.Args {
			if a == x {
				key := borrowSite{call, x, i}
				if !key.readOnly(e.bindings[key], writes) {
					return false
				}
			}
		}
		return true
	}
}
