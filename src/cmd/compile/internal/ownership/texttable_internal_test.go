// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"strconv"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestTextTableAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.text", "text")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("init"), types.NewSignature(nil, nil, nil))
	fn.SetIsPackageInit(true)
	typ := types.NewSlice(types.Types[types.TSTRING])
	x := ir.NewNameAt(pos, pkg.Lookup("Labels"), typ)
	x.Class = ir.PEXTERN
	value := ir.NewString(pos, "red")
	lit := ir.NewCompLitExpr(pos, ir.OSLICELIT, typ, ir.Nodes{value})
	lit.Len = 1
	def := ir.NewAssignStmt(pos, x, lit)
	x.Defn = def
	check := func(want bool) {
		t.Helper()
		if tableLoans(nil).use(fn, x, def, nil, true) != want {
			t.Fatalf("want valid definition = %t", want)
		}
	}
	check(true)
	x.SetAddrtaken(true)
	check(false)
	x.SetAddrtaken(false)
	lit.RType = x
	check(false)
	lit.RType = nil
	lit.Prealloc = x
	check(false)
	lit.Prealloc = nil
	lit.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
	check(false)
	lit.SetInit(nil)
	lit.List[0] = ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	check(false)
	lit.List[0] = value
	fn.SetIsPackageInit(false)
	check(false)
	fn.SetIsPackageInit(true)
	check(true)
	idx := ir.NewIndexExpr(pos, x, ir.NewInt(pos, 0))
	idx.SetType(types.Types[types.TSTRING])
	idx.SetTypecheck(1)
	if !tableLoans(nil).use(fn, x, idx, ir.NewReturnStmt(pos, ir.Nodes{idx}), true) {
		t.Fatal("rejected indexed read")
	}
	if !PermanentMapKey(idx) || !PermanentMapKey(value) {
		t.Fatal("failed to recognize program-lifetime key bytes")
	}
	x.Class = ir.PAUTO
	if PermanentMapKey(idx) {
		t.Fatal("accepted indexed local without a lifetime proof")
	}
	x.Class = ir.PEXTERN
	x.SetAddrtaken(true)
	if PermanentMapKey(idx) {
		t.Fatal("accepted address-taken table")
	}
	x.SetAddrtaken(false)
	for _, g := range []ir.Node{
		ir.NewAssignStmt(pos, idx, value),
		ir.NewAssignOpStmt(pos, ir.OADD, idx, value),
		ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{ir.BlankNode, idx}, ir.Nodes{value, value}),
		ir.NewRangeStmt(pos, nil, idx, x, nil, false),
		ir.NewAddrExpr(pos, idx),
	} {
		if tableLoans(nil).use(fn, x, idx, g, true) {
			t.Errorf("accepted write or alias through %v", g.Op())
		}
	}
}

// Vary the positions occupied by the same table and the independently
// certified read-only parameter bits on either side of a byte boundary.
func FuzzTextTableCall(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.tablecall", "tablecall")
	typ := types.NewSlice(types.Types[types.TSTRING])
	x := ir.NewNameAt(pos, pkg.Lookup("Names"), typ)
	x.Class = ir.PEXTERN
	other := ir.NewNameAt(pos, pkg.Lookup("Other"), typ)
	params := make([]*types.Field, 16)
	for i := range params {
		params[i] = types.NewField(pos, nil, typ)
	}
	target := ir.NewFunc(pos, pos, pkg.Lookup("Read"), types.NewSignature(nil, params, nil))
	for _, mask := range []uint16{0, 1, 255, 256, 257, 65535} {
		f.Add(mask, mask, uint8(0))
		f.Add(mask, mask>>1, uint8(0))
	}
	f.Fuzz(func(t *testing.T, provided, read uint16, flags uint8) {
		old := typecheck.Target
		defer func() { typecheck.Target = old }()
		typecheck.Target = ir.NewPackage(true)
		if flags&1 == 0 {
			saveSummary(typecheck.Target, target, ir.OwnershipSummary{ReadOnly: []byte{byte(read), byte(read >> 8)}})
		}
		args := make(ir.Nodes, len(params))
		for i := range args {
			args[i] = other
			if provided&(1<<i) != 0 {
				args[i] = x
			}
		}
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, args)
		call.GoDefer = flags&2 != 0
		call.NoInline = flags&4 == 0
		if flags&8 != 0 {
			call.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
		}
		if flags&16 != 0 {
			call.Args = call.Args[1:]
		}
		if flags&32 != 0 {
			call.RType = x
		}
		if flags&64 != 0 {
			call.KeepAlive = []*ir.Name{x}
		}
		if flags&128 != 0 {
			call.DeferAt = x
		}
		want := flags == 0 && provided != 0 && provided&^read == 0
		if tableLoans(nil).use(target, x, call, nil, true) != want {
			t.Fatalf("argument mask %x, read mask %x, flags %x", provided, read, flags)
		}
	})
}

// Compare backwards origin tracing with a forward fixed point over
// independent declarations. Include shared tails, cycles, hidden effects,
// ordinary parameters and slice views in arbitrary declaration order.
func FuzzTextTableLoans(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.tableloan", "tableloan")
	typ := types.NewSlice(types.Types[types.TSTRING])
	global := ir.NewNameAt(pos, pkg.Lookup("Names"), typ)
	global.Class = ir.PEXTERN
	for _, data := range [][]byte{{0}, {3, 4, 0}, {3, 2, 0}, {64, 66, 67}, {0, 1, 34, 194}, {0, 2, 2, 2, 3, 4, 4}} {
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 30 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), types.NewSignature(nil, nil, nil))
		param := ir.NewNameAt(pos, pkg.Lookup("param"), typ)
		param.Class, param.Curfn = ir.PPARAM, fn
		nodes := []*ir.Name{global, param}
		for i := range data {
			x := ir.NewNameAt(pos, pkg.Lookup("v"+strconv.Itoa(i)), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			nodes = append(nodes, x)
		}
		fn.Dcl = nodes[2:]
		for i, b := range data {
			x := nodes[i+2]
			var src ir.Node = nodes[int(b&31)%len(nodes)]
			if b&64 != 0 {
				s := ir.NewSliceExpr(pos, ir.OSLICE, src, nil, nil, nil)
				s.SetType(typ)
				if b&128 != 0 {
					s.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
				}
				src = s
			}
			as := ir.NewAssignStmt(pos, x, src)
			as.Def = b&32 == 0
			x.Defn = as
		}
		want := make([]bool, len(nodes))
		want[0] = true
		for changed := true; changed; {
			changed = false
			for i, b := range data {
				if !want[i+2] && b&32 == 0 && b&192 != 192 && want[int(b&31)%len(nodes)] {
					want[i+2] = true
					changed = true
				}
			}
		}
		got := collectTableLoans(fn)
		for i, x := range nodes {
			if got.table(x) != want[i] {
				t.Fatalf("declarations %x, node %d: got %t, want %t", data, i, got.table(x), want[i])
			}
		}
	})
}

func TestTextTableViewAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.tableview", "tableview")
	typ := types.NewSlice(types.Types[types.TSTRING])
	global := ir.NewNameAt(pos, pkg.Lookup("Names"), typ)
	global.Class = ir.PEXTERN
	fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), types.NewSignature(nil, nil, nil))
	x := ir.NewNameAt(pos, pkg.Lookup("alias"), typ)
	x.Class, x.Curfn = ir.PAUTO, fn
	fn.Dcl = []*ir.Name{x}
	s := ir.NewSliceExpr(pos, ir.OSLICE, global, ir.NewInt(pos, 1), nil, nil)
	s.SetType(typ)
	as := ir.NewAssignStmt(pos, x, s)
	as.Def = true
	x.Defn = as
	check := func(want bool) {
		t.Helper()
		loans := collectTableLoans(fn)
		if loans.use(fn, global, s, as, true) != want {
			t.Fatalf("want valid final table loan = %t", want)
		}
	}
	check(false)
	s.SetBounded(true)
	check(true)
	x.SetAddrtaken(true)
	check(false)
	x.SetAddrtaken(false)
	as.Def = false
	check(false)
	as.Def = true
	x.Defn = nil
	check(false)
}
