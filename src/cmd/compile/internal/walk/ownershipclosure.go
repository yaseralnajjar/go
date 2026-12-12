// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package walk

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/ownership"
	"cmd/compile/internal/types"
)

// order must see ordinary direct calls to the original function body.
func lowerStoredClosures(fn *ir.Func, plans []*ir.OwnershipClosure) bool {
	if slices.ContainsFunc(plans, func(p *ir.OwnershipClosure) bool { return p.Captures != nil }) &&
		ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OINLCALL }) {
		base.ErrorfAt(fn.Pos(), 0, "ownership: cannot verify an inlined host with stored pointer captures")
		return false
	}
	if !ownership.CheckClosureUses(fn, plans) || !ownership.CheckBorrowDrops(fn) {
		return false
	}
	for _, p := range plans {
		if p.Name.Addrtaken() || p.Name.Esc() == ir.EscHeap || p.Literal.Esc() == ir.EscHeap {
			base.ErrorfAt(p.Name.Pos(), 0, "ownership: stored closure must remain local")
			return false
		}
		if !ownership.CheckBorrowCaptures(p) {
			base.ErrorfAt(p.Literal.Pos(), 0, "ownership: cannot verify read-only pointer capture after escape")
			return false
		}
		for _, captured := range p.Literal.Func.ClosureVars {
			outer := captured.Outer
			if outer == nil || outer.Curfn != fn || outer.Esc() == ir.EscHeap ||
				outer.Class != ir.PAUTO && outer.Class != ir.PPARAM ||
				!outer.Type().IsInteger() && !outer.Type().IsBoolean() && !(p.Captures != nil && outer.Type().IsPtr()) {
				base.ErrorfAt(captured.Pos(), 0, "ownership: stored closure capture must remain in the enclosing frame")
				return false
			}
		}
		if p.Literal.Func.Type() != p.Literal.Type() {
			base.ErrorfAt(p.Literal.Pos(), 0, "ownership: stored closure entry already transformed")
			return false
		}
		for _, call := range p.Calls {
			if call.Fun != p.Name || ir.StaticValue(call.Fun) != p.Literal {
				base.ErrorfAt(call.Pos(), 0, "ownership: cannot verify stored closure target")
				return false
			}
		}
	}
	erased := make(map[ir.Node]bool, 2*len(plans))
	for _, p := range plans {
		erased[p.Name], erased[p.Literal] = true, true
		if len(p.Calls) > 0 && p.Literal.Func.IsClosure() {
			hoistClosureCaptures(p.Literal.Func)
		}
		for _, call := range p.Calls {
			bindClosureCall(call, p.Literal)
			for i, cap := range p.Captures {
				if cap.Type.IsPtr() && (call.Fun != p.Literal.Func.Nname || call.Args[i] != cap.Outer || call.Fun.Type().Param(i).Nname != cap.Inner) {
					base.ErrorfAt(call.Pos(), 0, "ownership: unverified hidden pointer argument")
					return false
				}
			}
		}
		// The binding and its declaration no longer have storage. Preserve
		// the evaluation of any other initializer on the statement.
		p.Definition.SetInit(slices.DeleteFunc(p.Definition.Init(), func(n ir.Node) bool {
			d, ok := n.(*ir.Decl)
			return ok && d.X == p.Name
		}))
		p.Definition.X, p.Definition.Y = ir.BlankNode, ir.NewZero(p.Name.Pos(), types.Types[types.TINT])
		p.Name.Defn = nil
	}
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(n *ir.Name) bool { return erased[n] })
	// A prepared direct entry has a new signature. Materializing its old
	// function value would let an indirect call use the wrong argument layout.
	var survived func(ir.Node) bool
	survived = func(n ir.Node) bool {
		if erased[n] {
			base.ErrorfAt(n.Pos(), 0, "ownership: stored closure binding survived direct-call lowering")
			return true
		}
		return ir.DoChildrenWithHidden(n, survived)
	}
	if slices.ContainsFunc(fn.Body, survived) {
		return false
	}
	enrolled := make(map[*ir.Func]int, len(fn.Closures))
	for _, f := range fn.Closures {
		enrolled[f]++
	}
	for _, p := range plans {
		f := p.Literal.Func
		want := 0
		if len(p.Calls) != 0 && f.IsClosure() {
			want = 1
		}
		if f.Needctxt() || enrolled[f] != want {
			base.ErrorfAt(f.Pos(), 0, "ownership: inconsistent stored closure entry")
			return false
		}
	}
	return true
}
