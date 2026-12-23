// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/staticinit"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A private package pointer initialized with fresh storage can live as
// its value for the lifetime of the process. The pointer must have no
// observable identity. Check all bodies, including those later omitted
// from a reduced archive, before replacing the initializer. Reuse the
// usual package-state rules for publication, mutation and worker access.
func lowerStaticCells(pkg *ir.Package) {
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		var cells cellBindings
		for _, stmt := range fn.Body {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || as.Op() != ir.OAS || len(as.Init()) != 0 || as.Y == nil {
				break
			}
			x, ok := as.X.(*ir.Name)
			if !ok || x.Defn != as || x.Sym().Pkg != types.LocalPkg || !packageStorage(x) || ir.IsBlank(x) {
				break
			}
			// Do not move an allocation before an initializer that could
			// observe a zero pointer through a call.
			if as.Y.Op() == ir.OLITERAL && len(as.Y.Init()) == 0 {
				continue
			}
			v := staticCellValue(fn, x, as.Y)
			if v == nil {
				break
			}
			if cells == nil {
				cells = make(cellBindings)
			}
			cells[x] = cellBinding{owner: &cellOwner{root: x, init: v}}
		}
		if len(cells) != 0 {
			normalizeStaticVersions(pkg, cells)
			if len(cells) != 0 {
				replaceStaticCells(pkg, cells)
			}
		}
		return
	}
}

func staticCellValue(fn *ir.Func, x *ir.Name, rhs ir.Node) ir.Node {
	if types.IsExported(x.Sym().Name) || x.Embed != nil || !pointer(x.Type()) || rhs.Type() != x.Type() {
		return nil
	}
	elem := x.Type().Elem()
	if !packageField(elem) {
		return nil
	}
	if n, ok := rhs.(*ir.UnaryExpr); ok && n.Op() == ir.ONEW && n.X.Op() == ir.OTYPE && len(n.Init()) == 0 {
		return typecheck.Expr(ir.NewZero(rhs.Pos(), elem))
	}
	if init := newInitializer(fn, rhs); init != nil {
		switch v := init.Y; v.Op() {
		case ir.OLITERAL:
			if len(v.Init()) == 0 {
				return v
			}
		case ir.OARRAYLIT, ir.OSTRUCTLIT:
			if constantElements(v) {
				return v
			}
		}
	}
	if lit := literalInitializer(rhs); lit != nil && constantElements(lit) {
		return lit
	}
	return nil
}

func cellProjection(n ir.Node) *ir.Name {
	x, _ := projectionBase(n).(*ir.Name)
	return x
}

func projectionBase(n ir.Node) ir.Node {
	if len(n.Init()) != 0 {
		return nil
	}
	var base ir.Node
	switch v := n.(type) {
	case *ir.StarExpr:
		if v.Op() == ir.ODEREF {
			base = v.X
		}
	case *ir.SelectorExpr:
		if v.Op() == ir.ODOTPTR && v.Prealloc == nil {
			base = v.X
		}
	}
	return base
}

// Project the same field after replacing the pointer by its contents.
func projectCell(n, value ir.Node) ir.Node {
	if sel, ok := n.(*ir.SelectorExpr); ok {
		sel.X = value
		sel.SetOp(ir.ODOT)
		return sel
	}
	return value
}

func replaceStaticCells(pkg *ir.Package, cells cellBindings) {
	for _, fn := range pkg.Funcs {
		if concreteBody(fn) {
			cells.collect(fn, false)
		}
	}
	cells.check(pkg, nil)
	// Allocate in declaration order so generated names are deterministic.
	for _, x := range pkg.Externs {
		b := cells[x].owner
		if b == nil || b.invalid {
			continue
		}
		slot := staticinit.StaticName(x.Type().Elem())
		slot.SetPos(x.Pos())
		def := x.Defn.(*ir.AssignStmt)
		def.X, def.Y = slot, b.init
		slot.Defn = def
		b.storage = slot
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, cells.replaced)
	for _, fn := range pkg.Funcs {
		cells.saveIndices(pkg, fn)
		cells.rewrite(fn)
	}
}
