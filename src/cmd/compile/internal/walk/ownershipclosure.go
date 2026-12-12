// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package walk

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/ownership"
	"cmd/compile/internal/types"
	"slices"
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
		for _, call := range p.Calls {
			if call.Fun != p.Name || ir.StaticValue(call.Fun) != p.Literal {
				base.ErrorfAt(call.Pos(), 0, "ownership: cannot verify stored closure target")
				return false
			}
		}
	}
	for _, p := range plans {
		for _, call := range p.Calls {
			call.Fun = p.Literal.Func.Nname
		}
		// Preserve the statement's initializers, including declarations.
		// The scalar literal and the capture-free binding have no effects.
		p.Definition.X, p.Definition.Y = ir.BlankNode, ir.NewZero(p.Name.Pos(), types.Types[types.TINT])
		p.Name.Defn = nil
	}
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(n *ir.Name) bool {
		for _, p := range plans {
			if n == p.Name {
				return true
			}
		}
		return false
	})
	return true
}
