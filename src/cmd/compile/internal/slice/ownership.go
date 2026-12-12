// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package slice

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Ordinary append can use the full small buffer once per stack frame.
// Inlining an owner into a loop shares that one use between iterations.
// A checked call keeps its own frame, so its cap can agree on the first
// invocation and differ on the next one. The size-class buffer (UseBuf)
// can be reused on every invocation and does not have this ambiguity.
func checkOwnershipFrame(fn *ir.Func) {
	if fn.Pragma&ir.Noinline != 0 || fn.Sym().Name == "main" && fn.Sym().Pkg.Name == "main" {
		return
	}
	var candidates []*ir.CallExpr
	exposed := make(map[*ir.Name]bool)
	expose := func(n ir.Node) {
		for {
			switch x := n.(type) {
			case *ir.SliceExpr:
				n = x.X
			case *ir.ConvExpr:
				n = x.X
			case *ir.Name:
				exposed[x] = true
				return
			default:
				return
			}
		}
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch x := n.(type) {
		case *ir.UnaryExpr:
			if x.Op() == ir.OCAP && x.X.Type().IsSlice() {
				expose(x.X)
			}
		case *ir.SliceExpr:
			expose(x.X)
		case *ir.CallExpr:
			if x.Op() == ir.OCALLFUNC {
				for _, arg := range x.Args {
					if arg.Type().IsSlice() {
						expose(arg)
					}
				}
			} else if x.Op() == ir.OAPPEND && typecheck.Target.OwnershipAppends[x] != nil &&
				!x.UseBuf && x.Esc() == ir.EscNone && oncePerFrame(x) {
				candidates = append(candidates, x)
			}
		}
	})
	for _, a := range candidates {
		p := a.Args[0].(*ir.Name)
		if exposed[p] {
			base.ErrorfAt(a.Pos(), 0, "ownership: slice capacity may change if %v is inlined into a loop", fn.Sym())
			delete(exposed, p)
		}
	}
}

// The full-buffer path requires an empty slice, an insufficient old cap,
// and a requested length no larger than the full buffer.
func oncePerFrame(a *ir.CallExpr) bool {
	p := a.Args[0].(*ir.Name)
	width := p.Type().Elem().Size()
	count := int64(len(a.Args) - 1)
	if width == 0 || count*width > int64(base.Debug.VariableMakeThreshold) {
		return false
	}
	if as, ok := p.Defn.(*ir.AssignStmt); ok {
		if m, ok := as.Y.(*ir.MakeExpr); ok && m.Op() == ir.OMAKESLICE {
			if ir.Int64Val(m.Len) != 0 || m.Cap != nil && ir.Int64Val(m.Cap) >= count {
				return false
			}
		}
	}
	return true
}
