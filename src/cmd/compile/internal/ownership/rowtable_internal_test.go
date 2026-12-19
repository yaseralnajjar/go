// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// The checker and the pre-walk audit both reconstruct these relations.
// Preserve the types and machine layout while changing individual edges.
func TestRowTableUses(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("row.table", "table")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("visit"), types.NewSignature(nil, nil, nil))
	text := types.Types[types.TSTRING]
	f := types.NewField(pos, pkg.Lookup("Name"), text)
	row := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Row")))
	row.SetUnderlying(types.NewStruct([]*types.Field{f}))
	types.CalcSize(row)
	rows := types.NewSlice(row)
	table := ir.NewNameAt(pos, pkg.Lookup("Rows"), rows)
	table.Class = ir.PEXTERN
	other := ir.NewNameAt(pos, pkg.Lookup("Other"), rows)
	other.Class = ir.PEXTERN
	idx := ir.NewIndexExpr(pos, table, ir.NewInt(pos, 0))
	idx.SetType(row)
	column := func(x ir.Node) *ir.SelectorExpr {
		v := ir.NewSelectorExpr(pos, ir.ODOT, x, f.Sym)
		v.Selection = f
		v.SetType(text)
		v.SetTypecheck(1)
		return v
	}
	field := column(idx)
	read := ir.NewReturnStmt(pos, ir.Nodes{field})
	write := ir.NewAssignStmt(pos, field, ir.NewString(pos, "new"))
	valid := func() bool { return rowUse(fn, table, idx, field, read) }
	if !valid() || rowUse(fn, table, idx, field, write) {
		t.Fatal("expected read-only table access")
	}
	idx.X = other
	if valid() {
		t.Fatal("accepted a different table")
	}
	idx.X = table
	field.Selection = types.NewField(pos, f.Sym, text)
	if valid() {
		t.Fatal("accepted a different field")
	}
	field.Selection = f
	if !valid() || rowUse(fn, table, idx, field, ir.NewAddrExpr(pos, field)) {
		t.Fatal("accepted address of shared field")
	}

	v := ir.NewNameAt(pos, pkg.Lookup("v"), row)
	v.Curfn, v.Class = fn, ir.PAUTO
	loop := ir.NewRangeStmt(pos, nil, v, table, nil, true)
	loop.Def = true
	v.Defn = loop
	slot := column(v)
	set := ir.NewAssignStmt(pos, slot, ir.NewString(pos, "updated"))
	assign := func() bool { return rowUse(fn, v, slot, set, nil) }
	if !assign() || !rowUse(fn, table, loop, nil, nil) {
		t.Fatal("rejected copied field")
	}
	set.Y = ir.NewNameAt(pos, pkg.Lookup("dynamic"), text)
	if assign() {
		t.Fatal("accepted string without static lifetime")
	}
	set.Y = ir.NewString(pos, "again")
	loop.Def = false
	if assign() || rowUse(fn, table, loop, nil, nil) {
		t.Fatal("accepted reassigned range value")
	}
	loop.Def = true
	v.SetAddrtaken(true)
	if assign() || rowUse(fn, table, loop, nil, nil) {
		t.Fatal("accepted alias of range variable")
	}
}
