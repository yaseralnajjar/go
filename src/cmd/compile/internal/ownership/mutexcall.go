// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Record or verify the same wait edge whether the inner acquisition
// is explicit or at the entry to a helper.
func (a *mutexAudit) nested(outer, inner *ir.Name, at ir.Node) bool {
	if outer.Class != ir.PEXTERN || inner.Class != ir.PEXTERN {
		a.fail(at, "nested locks require private package mutexes")
		return false
	}
	if !a.fixed {
		a.order = append(a.order, lockEdge{outer, inner, at})
		return true
	}
	if rank := a.ranks[outer]; rank == 0 || a.ranks[inner] <= rank {
		a.fail(at, "nested mutex acquisition violates the checked lock order")
		return false
	}
	return true
}

// A projection from a returned snapshot reads a private copy. Check
// the call once, including all arguments evaluated under the outer lock.
func (a *mutexAudit) readValue(lock *ir.Name, n ir.Node) bool {
	for v := n; ; {
		switch x := v.(type) {
		case *ir.CallExpr:
			return a.guardedCall(lock, x)
		case *ir.SelectorExpr:
			if x.Op() == ir.ODOTPTR {
				return a.place(lock, n, false) != nil
			}
			if x.Op() != ir.ODOT || x.Prealloc != nil || len(x.Init()) != 0 || x.Selection == nil {
				return false
			}
			v = x.X
		default:
			return a.place(lock, n, false) != nil
		}
	}
}

// Arguments run under the caller's lock. The callee acquires its
// own lock only after all of them have been evaluated.
func (a *mutexAudit) guardedCall(lock *ir.Name, call *ir.CallExpr) bool {
	fn := directTarget(call)
	h, ok := a.helpers[fn]
	if !ok || lock == nil || call.GoDefer || call.IsDDD || call.DeferAt != nil || call.RType != nil ||
		len(call.Init()) != 0 || len(call.KeepAlive) != 0 || call.Fun != fn.Nname {
		return false
	}
	sig := fn.Type()
	if sig.IsVariadic() || sig.NumParams() != len(call.Args) || sig.NumResults() > 1 {
		return false
	}
	for i, arg := range call.Args {
		t := sig.Param(i).Type
		if !packageField(t) || !types.Identical(t, arg.Type()) || !a.value(lock, arg) {
			return false
		}
	}

	if h.Trips > parallelWork/max(1, a.trips) {
		a.fail(call, "critical section helper exceeds the scheduler iteration budget")
		return false
	}
	a.work = max(a.work, h.Trips*max(1, a.trips))
	if a.required != nil {
		a.required[fn] = h
	}
	return a.nested(lock, h.Lock, call)
}

// Discover single-section helpers bottom up. Recursive calls cannot
// acquire the same lock again. Only retain contracts actually used by
// the package audit, which also checks every guard and acquisition edge.
func lockHelpers(pkg *ir.Package) map[*ir.Func]ir.OwnershipLockHelper {
	helpers := make(map[*ir.Func]ir.OwnershipLockHelper)
	local := make(map[*ir.Func]bool, len(pkg.Funcs))
	for _, fn := range pkg.Funcs {
		local[fn] = true
	}
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if !local[fn] {
				continue
			}
			if h := lockHelper(fn, helpers); h.Lock != nil {
				helpers[fn] = h
			}
		}
	})
	return helpers
}

// Check the helper's own body before walk. Reading another function's
// body at a call site would depend on which function was lowered first.
func lockHelper(fn *ir.Func, helpers map[*ir.Func]ir.OwnershipLockHelper) ir.OwnershipLockHelper {
	var invalid ir.OwnershipLockHelper
	if !concreteBody(fn) || fn.Sym().Linkname != "" || fn.ABIWrapper() || fn.Pragma&^(ir.Noinline|ir.Nosplit) != 0 {
		return invalid
	}
	sig := fn.Type()
	body := fn.Body
	if ret, ok := body[len(body)-1].(*ir.ReturnStmt); ok {
		if len(ret.Init()) != 0 || len(ret.Results) != sig.NumResults() || len(ret.Results) > 1 {
			return invalid
		}
		for _, result := range ret.Results {
			x, ok := result.(*ir.Name)
			if !ok || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() || x.Class != ir.PAUTO && x.Class != ir.PPARAMOUT ||
				!packageField(x.Type()) || !types.Identical(x.Type(), sig.Result(0).Type) {
				return invalid
			}
		}
		body = body[:len(body)-1]
	} else if sig.NumResults() != 0 {
		return invalid
	}
	if len(body) < 2 {
		return invalid
	}
	inner, acquire := mutexCall(body[0])
	end, release := mutexCall(body[len(body)-1])
	if inner == nil || inner.Class != ir.PEXTERN || end != inner ||
		!(acquire == "Lock" && release == "Unlock" || acquire == "RLock" && release == "RUnlock") {
		return invalid
	}
	check := newMutexAudit(nil)
	check.fn, check.helpers = fn, helpers
	if !check.statements(inner, body[1:len(body)-1], acquire == "RLock") || check.bad != nil {
		return invalid
	}
	return ir.OwnershipLockHelper{Lock: inner, Trips: check.work}
}
