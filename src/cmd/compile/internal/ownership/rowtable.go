// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// The header, backing store and all string fields have program
// lifetime. Every checked package must preserve the same contents.
func packageRows(x *ir.Name) bool {
	return x != nil && x.Class == ir.PEXTERN && x.Type() != nil && (x.Type().IsSlice() || x.Type().IsArray()) &&
		tableLayout(x.Type().Elem()) && !sharedStorage(x)
}

func rowTable(n ir.Node) bool {
	x, ok := n.(*ir.Name)
	if !ok || !packageRows(x) {
		return false
	}
	// Unlike a slice header, an array is itself marked address-taken
	// by &table[i]. For a local array check each address in rowUse.
	// An importer must still treat the entire array as read-only.
	return packageStorage(x) || x.Type().IsArray() && x.Sym().Pkg == types.LocalPkg && x.Sym().Linkname == ""
}

func immutableTable(n ir.Node) bool { return textTable(n) || rowTable(n) || sharedScalarSlice(n) }

// A range declaration copies the row. Reusing an existing variable
// could replace a value with a different lifetime.
func rowIteration(x *ir.Name) *ir.RangeStmt {
	r, ok := x.Defn.(*ir.RangeStmt)
	if !ok || !r.Def || r.Value != x || x.Class != ir.PAUTO || x.IsClosureVar() || x.Addrtaken() || !rowTable(r.X) || !types.Identical(x.Type(), r.X.Type().Elem()) {
		return nil
	}
	return r
}

func rowField(n, base ir.Node) bool {
	s, ok := n.(*ir.SelectorExpr)
	t, op := base.Type(), ir.ODOT
	if t.IsPtr() {
		t, op = t.Elem(), ir.ODOTPTR
	}
	return ok && s.Op() == op && s.X == base && len(s.Init()) == 0 &&
		s.Selection != nil && t.IsStruct() && slices.Contains(t.Fields(), s.Selection) &&
		s.Selection.Sym == s.Sel && types.Identical(s.Selection.Type, s.Type()) && copyValue(s.Type())
}

func copiedRowField(fn *ir.Func, n ir.Node) bool {
	s, ok := n.(*ir.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := s.X.(*ir.Name)
	return ok && x.Curfn == fn && rowIteration(x) != nil && rowField(s, x)
}

// Check the same storage rule before lowering and again before walk.
// Addressing an element need not mark its slice header address-taken.
func (reads *presenceReads) checkRowUse(fn *ir.Func, x *ir.Name, w *nodeWalk) bool {
	if as := rowBinding(x); as != nil {
		if elementLookup(directTarget(as.Y)) {
			reads.checkElementUse(fn, x, as, w)
			return true
		}
		if !rowBorrowUse(fn, x, as, w.parent, w.grand) {
			reject(x, "lookup permits only reads of a present row")
		} else if field, ok := w.parent.(*ir.SelectorExpr); ok {
			*reads = append(*reads, presenceRead{field, x})
		}
		return true
	}
	if !packageRows(x) && rowIteration(x) == nil {
		return false
	}
	if !rowUse(fn, x, w.parent, w.grand, w.outer) {
		// A function stored in static data does not confer permission
		// to call it. Check the selector on both a row copy and a
		// direct index before diagnosing the surrounding operation.
		at := w.parent
		field := at
		if index, ok := at.(*ir.IndexExpr); ok && index.X == x {
			field = w.grand
		}
		if sel, ok := field.(*ir.SelectorExpr); ok && sel.Type() != nil && sel.Type().Kind() == types.TFUNC && sel.Op() == ir.ODOT {
			reject(sel, "cannot call, copy or modify a function field of a read-only table")
			return true
		}
		if at == nil {
			at = x
		}
		if x.Class == ir.PEXTERN {
			reject(at, "record table permits only field reads, range, len and cap")
		} else {
			reject(at, "range copy requires a direct field access and static string assignments")
		}
	}
	return true
}

func rowUse(fn *ir.Func, x *ir.Name, parent, grand, outer ir.Node) bool {
	if r := rowIteration(x); r != nil {
		if x.Curfn != fn {
			return false
		}
		if d, ok := parent.(*ir.Decl); ok {
			return d.X == x
		}
		if parent == r {
			return true
		}
		if !rowField(parent, x) {
			return false
		}
		// The copied row has no aliases. Scalar stores cannot
		// retain storage. A string store must preserve the original
		// program-lifetime guarantee for every later read.
		switch n := grand.(type) {
		case *ir.AssignStmt:
			if n.X == parent {
				return n.Y != nil && (scalar(parent.Type()) || staticText(n.Y))
			}
		case *ir.AssignOpStmt:
			if n.X == parent {
				return scalar(parent.Type())
			}
		}
		return tableValueRead(parent, grand)
	}
	if !rowTable(x) {
		return false
	}
	switch n := parent.(type) {
	case *ir.AssignStmt:
		return n == x.Defn && n.X == x && fn.IsPackageInit() && staticTable(x)
	case *ir.UnaryExpr:
		return n.X == x && (n.Op() == ir.OLEN || n.Op() == ir.OCAP)
	case *ir.RangeStmt:
		if n.X != x {
			return false
		}
		if n.Value == nil || ir.IsBlank(n.Value) {
			return true
		}
		p, ok := n.Value.(*ir.Name)
		return ok && p.Curfn == fn && rowIteration(p) == n
	case *ir.IndexExpr:
		if addr, ok := grand.(*ir.AddrExpr); ok {
			ret, ok := outer.(*ir.ReturnStmt)
			return ok && len(ret.Results) == 1 && ret.Results[0] == addr && n.X == x && rowLookup(fn) && returnedRow(fn, addr) == n
		}
		return n.Op() == ir.OINDEX && n.X == x && !n.Assigned && types.Identical(n.Type(), x.Type().Elem()) &&
			rowField(grand, n) && tableValueRead(grand, outer)
	}
	return false
}

func (c *checker) readRowField(field *ir.SelectorExpr) bool {
	switch row := field.X.(type) {
	case *ir.Name:
		return copiedRowField(c.fn, field) || c.live[row] == -1 && rowBinding(row) != nil && rowField(field, row)
	case *ir.IndexExpr:
		if row.Op() != ir.OINDEX || row.Assigned || len(row.Init()) != 0 || !rowTable(row.X) || !rowField(field, row) {
			return false
		}
		c.value(row.Index)
		c.proveIndex(row)
		if !row.Bounded() && !c.effects.indices.requireRow(c.fn, row) {
			reject(row, "record table requires a proven index")
		}
		return true
	}
	return false
}

func (c *checker) checkRowIndex(row *ir.IndexExpr) {
	c.value(row.Index)
	c.proveIndex(row)
	if !row.Bounded() {
		reject(row, "record table requires a proven index")
	}
}
