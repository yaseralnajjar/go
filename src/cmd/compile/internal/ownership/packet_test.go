// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestPacketViewProof(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	typecheck.Target = &ir.Package{}
	pos := src.NoXPos
	pkg := types.NewPkg("packet.proof", "proof")
	elem := types.Types[types.TUINT8]
	view := types.NewSlice(elem)
	results := []*types.Field{types.NewField(pos, nil, view)}
	fn := ir.NewFunc(pos, pos, pkg.Lookup("New"), types.NewSignature(nil, nil, results))
	array := types.NewArray(elem, 8)
	a, b := types.NewField(pos, pkg.Lookup("a"), array), types.NewField(pos, pkg.Lookup("b"), array)
	ptr := types.NewPtr(types.NewStruct([]*types.Field{a, b}))
	p, q := ir.NewNameAt(pos, pkg.Lookup("p"), ptr), ir.NewNameAt(pos, pkg.Lookup("q"), ptr)
	v := packetView{p, &packetLayout{fn, ptr, b, 3}}
	for _, name := range []string{"valid", "owner", "field", "element", "offset", "limit", "length", "capacity", "ordinal", "overflow", "missing", "width", "initializer"} {
		t.Run(name, func(t *testing.T) {
			fact := ir.OwnershipSummary{Result: fixedSliceResult, SliceField: 2, SliceLen: 3, SliceCap: 8, ElemBytes: 1}
			sel := ir.NewSelectorExpr(pos, ir.ODOTPTR, p, b.Sym)
			sel.Selection = b
			sel.SetType(array)
			sel.SetTypecheck(1)
			s := ir.NewSliceExpr(pos, ir.OSLICEARR, ir.NewAddrExpr(pos, sel), nil, ir.NewInt(pos, 3), nil)
			s.SetType(view)
			switch name {
			case "owner":
				sel.X = q
			case "field":
				sel.Selection = a
			case "element":
				s.SetType(types.NewSlice(types.Types[types.TINT8]))
			case "offset":
				s.Low = ir.NewInt(pos, 1)
			case "limit":
				s.Max = ir.NewInt(pos, 4)
			case "length":
				fact.SliceLen = 2
			case "capacity":
				fact.SliceCap = 7
			case "ordinal":
				fact.SliceField = 1
			case "overflow":
				fact.SliceField = ^uint64(0)
			case "missing":
				fact.Result = 0
			case "width":
				fact.ElemBytes = 2
			case "initializer":
				s.SetInit(ir.Nodes{ir.NewAssignStmt(pos, p, q)})
			}
			saveSummary(typecheck.Target, fn, fact)
			if got := v.valid(s); got != (name == "valid") {
				t.Fatalf("accepted=%v", got)
			}
		})
	}
}
