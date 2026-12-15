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

// A call overlapping a live loan is a provisional read. The forward
// checker must bind the very same argument to a checked formal. Only
// after following writes through the whole call graph can we decide
// whether these two loans may share storage.
type sharedRead struct {
	call  *ir.CallExpr
	name  *ir.Name
	index int
}

// Limit provisional reads to immediate calls with no returned reference.
// Retaining a pointer in a result, a deferred call or a worker requires a
// different lifetime proof.
func readCall(x *ir.Name, parent ir.Node) *ir.CallExpr {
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
func addReads(reads map[sharedRead]bool, call *ir.CallExpr, x *ir.Name) map[sharedRead]bool {
	if reads == nil {
		reads = make(map[sharedRead]bool)
	}
	for i, a := range call.Args {
		if a != x {
			continue
		}
		key := sharedRead{call, x, i}
		if reads[key] {
			break
		} // already recorded every occurrence in this call
		reads[key] = true
	}
	return reads
}

type readProof struct {
	target *ir.Func
	formal *ir.Name // nil for an imported read-only certificate
}

// Record evidence only on the normal checked borrow paths. Skipped
// arguments, unknown callees and transfers cannot discharge a read.
func (e *effects) bindRead(call *ir.CallExpr, fn *ir.Func, i int, arg argument, joined bool) {
	if !joined && len(e.required) == 0 || arg.param == nil && !arg.readOnly {
		return
	}
	x, ok := arg.at.(*ir.Name)
	if !ok {
		return
	}
	key := sharedRead{call, x, i}
	if e.required[key] || joined && readCall(x, call) != nil {
		if e.reads == nil {
			e.reads = make(map[sharedRead]readProof)
		}
		e.reads[key] = readProof{fn, arg.param}
	}
}

// Recheck the binding after lowering, including the receiver at position
// zero. A missing proof or a changed callee can never imply a read.
func (s sharedRead) valid(proof readProof, writes map[*ir.Name]bool) bool {
	fn := proof.target
	if fn == nil || s.index < 0 || s.index >= len(s.call.Args) || s.call.Args[s.index] != s.name || readCall(s.name, s.call) == nil {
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
	if s.index >= len(params) {
		return false
	}
	if p := proof.formal; p != nil {
		return params[s.index].Nname == p && p.Class == ir.PPARAM && p.Curfn == fn && !writes[p]
	}
	fact, ok := typecheck.Target.OwnershipSummaries[fn]
	return ok && readsParam(fact.ReadOnly, s.index)
}

// For a pointer chosen on different control-flow paths, a write may
// affect just one origin. Resolve all occurrences at each call and let
// the backward audit decide whether any of them overlap a live loan.
func (e *effects) sharedArguments(writes map[*ir.Name]bool) callReads {
	return func(call *ir.CallExpr, x *ir.Name) bool {
		for i, a := range call.Args {
			if a == x {
				key := sharedRead{call, x, i}
				if !key.valid(e.reads[key], writes) {
					return false
				}
			}
		}
		return true
	}
}
