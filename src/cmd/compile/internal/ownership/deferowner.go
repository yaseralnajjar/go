// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// bindDeferredCaptures puts late arguments first. A stable slice or
// map binding has the same header at registration and replay. Save
// it like an explicit defer argument so the existing loan, alias and
// retention checks cover the underlying storage. Only the header is
// fixed. The deferred call still sees subsequent element writes.
//
// Recovery may already have a suffix of saved arguments from a
// terminal store. Keep their order and append new snapshots to it.
func bindDeferredCaptures(host *ir.Func, call *ir.CallExpr, lit *ir.ClosureExpr, recovery bool) (saved int, invalid ir.Node) {
	fn := lit.Func
	var late, fixed []*ir.Name
	var owners map[*ir.Name]bool
	for _, v := range fn.ClosureVars {
		x := v.Outer
		if x == nil || x.Curfn != host || x.AutoTemp() || !types.Identical(x.Type(), v.Type()) {
			return 0, v
		}
		switch {
		case (scalar(x.Type()) || recovery && smallAggregate(x.Type())) && (x.Class == ir.PAUTO || x.Class == ir.PPARAM || x.Class == ir.PPARAMOUT):
		case pointer(x.Type()) && x.Class == ir.PAUTO && !x.Addrtaken():
			if owners == nil {
				owners = make(map[*ir.Name]bool)
			}
			owners[v] = true
		case (view(x.Type()) || BorrowableMapType(x.Type())) && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) &&
			!x.IsClosureVar() && !v.Addrtaken() && !ir.Reassigned(x):
			fixed = append(fixed, v)
			continue
		default:
			return 0, v
		}
		late = append(late, v)
	}
	if (!recovery || owners != nil) && !readOnlyCaptures(fn, owners) {
		return 0, lit
	}

	fn.ClosureVars = append(late, fixed...)
	args := make(ir.Nodes, 0, len(fn.ClosureVars)+len(call.Args))
	indirect := func(v *ir.Name) bool { return plainResult(v.Type()) }
	for _, v := range fn.ClosureVars {
		if indirect(v) {
			args = append(args, ir.NewAddrExpr(v.Pos(), v.Outer))
		} else {
			args = append(args, v.Outer)
		}
	}
	call.Args = append(args, call.Args...)
	liftEnvironment(fn, indirect)
	lit.SetType(fn.Type())
	return len(fixed), nil
}

// A lifted defer literal has one registration site. Every replay
// receives the same saved headers, so a length established at that
// site holds on entry to the literal. Never carry a fact about the
// registration into a late argument, or across a parameter write.
func (c *checker) deferredLengths(call *ir.CallExpr) {
	fn := directTarget(call)
	if fn == nil || c.handlers.lifted[fn] != call {
		return
	}
	for i, a := range call.Args {
		x, ok := a.(*ir.Name)
		if !ok || i < c.late[call] || !view(x.Type()) || i >= fn.Type().NumParams() {
			continue
		}
		p, _ := fn.Type().Param(i).Nname.(*ir.Name)
		if p != nil && p.Curfn == fn && p.Type() == x.Type() && !ir.Reassigned(p) {
			c.handlers.lengths[p] = c.extents[x].length
		}
	}
}
