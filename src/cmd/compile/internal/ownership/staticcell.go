// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/staticinit"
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
		var cells map[*ir.Name]ir.Node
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
				cells = make(map[*ir.Name]ir.Node)
			}
			cells[x] = v
		}
		if len(cells) != 0 {
			replaceStaticCells(pkg, cells)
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
		return ir.NewZero(rhs.Pos(), elem)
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
		if v.Op() == ir.ODOTPTR {
			base = v.X
		}
	}
	x, _ := base.(*ir.Name)
	return x
}

func replaceStaticCells(pkg *ir.Package, cells map[*ir.Name]ir.Node) {
	// The only legal occurrences are the definition, *p, and p.field.
	// A comparison, move, write to p itself or call argument disqualifies
	// that cell. Treat addresses of projected fields as aliases too.
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if cells[cellProjection(n)] != nil {
			return false
		}
		switch n := n.(type) {
		case *ir.AssignStmt:
			if x, ok := n.X.(*ir.Name); ok && cells[x] != nil && x.Defn == n {
				return false
			}
		case *ir.AddrExpr:
			if n.Op() == ir.OADDR {
				delete(cells, cellProjection(ir.OuterValue(n.X)))
			}
		case *ir.Name:
			delete(cells, n)
			return false
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, fn := range pkg.Funcs {
		for _, n := range fn.Body {
			visit(n)
		}
	}
	if len(cells) == 0 {
		return
	}

	// Allocate in declaration order so generated names are deterministic.
	storage := make(map[*ir.Name]*ir.Name, len(cells))
	for _, x := range pkg.Externs {
		if v := cells[x]; v != nil {
			slot := staticinit.StaticName(x.Type().Elem())
			slot.SetPos(x.Pos())
			def := x.Defn.(*ir.AssignStmt)
			def.X, def.Y = slot, v
			slot.Defn = def
			storage[x] = slot
		}
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { return storage[x] != nil })
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if slot := storage[cellProjection(n)]; slot != nil {
			if sel, ok := n.(*ir.SelectorExpr); ok {
				sel.X = slot
				sel.SetOp(ir.ODOT)
				return sel
			}
			return slot
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for _, fn := range pkg.Funcs {
		for i, n := range fn.Body {
			fn.Body[i] = edit(n)
		}
	}
}
