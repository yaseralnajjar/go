// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Shared scalar slices have a stable package header and static backing
// storage. Importers use only the observed header, never a length from
// another package. Private composite literals keep the stronger local
// specialization in collectTables.
func sharedScalarSlice(n ir.Node) bool {
	x, ok := n.(*ir.Name)
	if !ok || x == nil || x.Class != ir.PEXTERN || !x.Type().IsSlice() || !scalar(x.Type().Elem()) || !packageStorage(x) {
		return false
	}
	if types.IsExported(x.Sym().Name) {
		return true
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	return ok && staticBytes(as.Y)
}

// Match the string conversion that staticinit emits as a slice over
// data in the program image. No dynamic conversion or hidden operand
// can be skipped during package initialization.
func staticBytes(n ir.Node) bool {
	v, ok := n.(*ir.ConvExpr)
	return ok && v.Op() == ir.OSTR2BYTES && len(v.Init()) == 0 && v.X.Op() == ir.OLITERAL &&
		v.X.Type().IsString() && len(v.X.Init()) == 0 && v.Type().IsSlice() && v.Type().Elem().IsKind(types.TUINT8) &&
		v.TypeWord == nil && v.SrcRType == nil && v.ElemRType == nil && v.ElemElemRType == nil
}

func scalarTable(x *ir.Name) bool {
	return borrowedTable(x) || sharedScalarSlice(x)
}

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
		return n.X == x && n == x.Defn && fn.IsPackageInit() && (constantTable(n.Y) || staticTable(x))
	case *ir.RangeStmt:
		return n.X == x && n.Key != x && n.Value != x && sharedScalarSlice(x)
	case *ir.CallExpr:
		return sharedScalarSlice(x) && tableCall(n, x, final)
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
	if x, ok := v.(*ir.Name); ok && sharedScalarSlice(x) && tableCall(call, x, final) {
		return x
	}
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
