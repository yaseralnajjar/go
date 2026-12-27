// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

// A function can return new storage in some cases and older storage in others.
// Then its summary does not say who has to release a result, but the function can
// tell its caller each time it returns: by a mask that has a bit for each result
// word, which the runtime keeps for the caller. See ownhand and owntaken in package
// runtime.
//
// The function calls ownhand last of all on every path, also if no result is new.
// The caller calls owntaken directly after the statement, before it calls anything
// else. Both name the function by its entry address. So the caller does not take
// the answer of another function for the one it waits for, if this one comes from
// a package that is compiled without releases. An answer that is lost, or that
// the callee cannot give, makes the storage leak.

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
)

// maxTold is more than the number of result words of a function that tells which
// of them are new storage. Each has a bit in a uint64.
const maxTold = 64

// told reports whether the caller learns at run time who is responsible for what
// result w refers to. The caller is if the function says so, as it does only if
// the call has made the storage. Otherwise others may be.
//
// The function never says so of an unplanned result. If another object or result
// may own the storage, it could not tell either, because that depends on what the
// caller does with these.
func (sum *summary) told(w int32) bool {
	r := &sum.results[w]
	return sum.signals && r.mixed() && r.with == 0 && !r.unplanned
}

// canTell reports whether the code of the function can tell its caller which
// results are new storage. That has to be known before the code is changed, since
// the export data is written first. So lower does what this promises even if it
// has no other reason to change the function.
//
// The caller asks about the function that it calls, and the compiler replaces the
// call of an intrinsic function by other code. A closure cannot answer, because the
// linker identifies it by a hash of its code. If the deferred epilogue, which is
// another closure, had its address, each hash would depend on the other one.
func (v *solver) canTell() bool {
	why, _ := v.restricted()
	return why == "" && base.ReleaseLifetime() && v.Fn.OClosure == nil && !ir.IsIntrinsicSym(v.Fn.Sym()) && len(v.effect.results) < maxTold
}

// signals reports whether the caller needs to be told about any result.
func (v *solver) signals() bool {
	sum := v.effect
	sum.signals = v.tells
	for w := range sum.results {
		if sum.told(int32(w)) {
			return true
		}
	}
	return false
}

// concealed reports whether result w is new storage in some cases, and the caller
// does not learn in which.
func (v *solver) concealed(w int32) bool {
	r := &v.effect.results[w]
	return r.mixed() && !(v.tells && r.with == 0)
}

// told reports whether cell c is a result, and the function tells its caller
// whether it is new storage.
func (l *lowering) told(c int32) bool {
	return c >= firstCell && l.Slots[l.owner[c]].Kind == slotResult && l.effect.told(l.resultWord(c))
}

// source returns the call whose result is the storage of a site, and the number
// of the result word.
func (l *lowering) source(id siteID) (call *Event, word int32) {
	i := slices.IndexFunc(l.plan[id], func(s step) bool { return s.from == created })
	call = l.plan[id][i].event
	return call, int32(slices.Index(slices.Concat(call.Call.Sites...), id))
}

// canAsk reports whether code after stretch s can ask the callee about the storage
// of a site. Another callee may have its say before that if the call is not the
// last one. The callers of a function in assembly use another address than its own.
func (l *lowering) canAsk(id siteID, s *stretch) bool {
	call, _ := l.source(id)
	return call == s.call && call.Call.Static.ABI == obj.ABIInternal
}

// ask returns a condition that is true if the call has made the storage of a site.
// It adds code to list, the first for the position after the statement, unless
// that is there already for another result.
func (l *lowering) ask(id siteID, list *ir.Nodes) ir.Node {
	call, w := l.source(id)
	n := l.answers[call]
	if n == nil {
		n = typecheck.TempAt(base.Pos, l.Fn, types.Types[types.TUINT64])
		l.answers[call] = n
		list.Append(assign(n, typecheck.Call(base.Pos, typecheck.LookupRuntime("owntaken"), []ir.Node{entry(call.Call.Static)}, false)))
	}
	return ir.NewBinaryExpr(base.Pos, ir.ONE, ir.NewBinaryExpr(base.Pos, ir.OAND, n, maskOf(w)), maskOf())
}

// tell returns the statement that tells the caller which results are new storage.
// The code may be in a closure, but the address is always that of the function.
func (l *lowering) tell(mask *ir.Name) ir.Node {
	return typecheck.Call(base.Pos, typecheck.LookupRuntime("ownhand"), []ir.Node{mask, entry(l.Fn)}, false)
}

// entry returns an expression for the entry address of fn.
func entry(fn *ir.Func) ir.Node {
	return typecheck.Expr(ir.NewUnaryExpr(base.Pos, ir.OCFUNC, fn.Nname))
}

// maskOf returns a constant with a bit for each of the given result words.
func maskOf(words ...int32) ir.Node {
	x := uint64(0)
	for _, w := range words {
		x |= 1 << w
	}
	return ir.NewBasicLit(base.Pos, types.Types[types.TUINT64], constant.MakeUint64(x))
}
