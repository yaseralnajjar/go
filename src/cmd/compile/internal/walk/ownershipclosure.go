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
	if !ownership.CheckClosureUses(fn, plans) {
		return false
	}
	for _, p := range plans {
		if p.Name.Addrtaken() || p.Name.Esc() == ir.EscHeap || p.Literal.Esc() == ir.EscHeap {
			base.ErrorfAt(p.Name.Pos(), 0, "ownership: stored closure must remain local")
			return false
		}
		for _, captured := range p.Literal.Func.ClosureVars {
			outer := captured.Outer
			if outer == nil || outer.Curfn != fn || outer.Esc() == ir.EscHeap ||
				outer.Class != ir.PAUTO && outer.Class != ir.PPARAM ||
				!outer.Type().IsInteger() && !outer.Type().IsBoolean() {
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
	locals := make(map[*ir.Name]bool, len(plans))
	for _, p := range plans {
		locals[p.Name] = true
		if len(p.Calls) > 0 && p.Literal.Func.IsClosure() {
			hoistClosureCaptures(p.Literal.Func)
		}
		for _, call := range p.Calls {
			bindClosureCall(call, p.Literal)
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
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(n *ir.Name) bool { return locals[n] })
	return true
}
