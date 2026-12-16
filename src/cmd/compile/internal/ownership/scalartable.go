// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Slicing an array takes its address. Admit that address only for a
// private table whose every use is checked before and after inlining.
// The backing array has static storage and never becomes a writable place.
func borrowedTable(x *ir.Name) bool {
	return x.Class == ir.PEXTERN && x.Addrtaken() && x.Sym().Pkg == types.LocalPkg &&
		!staticDictionary(x) && !types.IsExported(x.Sym().Name) && x.Sym().Linkname == "" && x.Embed == nil &&
		x.Type().IsArray() && !x.Type().HasShape() && scalar(x.Type().Elem())
}

func scalarTableUse(fn *ir.Func, x *ir.Name, parent, grand, outer ir.Node, final bool) bool {
	switch n := parent.(type) {
	case *ir.AssignStmt:
		return n.X == x && n == x.Defn && fn.IsPackageInit() && constantTable(n.Y)
	case *ir.UnaryExpr:
		return n.X == x && (n.Op() == ir.OLEN || n.Op() == ir.OCAP)
	case *ir.IndexExpr:
		return tableIndexRead(x, n, grand)
	case *ir.AddrExpr:
		s, ok := grand.(*ir.SliceExpr)
		if !ok || s.X != n {
			return false
		}
		call, ok := outer.(*ir.CallExpr)
		return ok && tableArgument(call, s, final) == x
	}
	return false
}

// The slice must be consumed by the immediate synchronous call. Its
// capacity, including an explicit third bound, is observable by the callee.
// Prove each bound before removing the bounds checks.
func tableArgument(call *ir.CallExpr, v ir.Node, final bool) *ir.Name {
	s, ok := v.(*ir.SliceExpr)
	if !ok || len(s.Init()) != 0 || final && !s.Bounded() {
		return nil
	}
	switch s.Op() {
	case ir.OSLICEARR:
		if s.Max != nil {
			return nil
		}
	case ir.OSLICE3ARR:
		if s.High == nil || s.Max == nil {
			return nil
		}
	default:
		return nil
	}
	a, ok := s.X.(*ir.AddrExpr)
	if !ok || a.Op() != ir.OADDR || a.Prealloc != nil || len(a.Init()) != 0 {
		return nil
	}
	x, ok := a.X.(*ir.Name)
	if !ok || !borrowedTable(x) || !a.Type().IsPtr() || !types.Identical(a.Type().Elem(), x.Type()) ||
		!s.Type().IsSlice() || !types.Identical(s.Type().Elem(), x.Type().Elem()) {
		return nil
	}
	for _, b := range []ir.Node{s.Low, s.High, s.Max} {
		if b != nil && (b.Op() != ir.OLITERAL || len(b.Init()) != 0) {
			return nil
		}
	}
	size := x.Type().NumElem()
	lo, hi, max := bound(s.Low, 0), bound(s.High, size), bound(s.Max, size)
	if lo < 0 || lo > hi || hi > max || max > size || !tableCall(call, s, final) {
		return nil
	}
	return x
}
