// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"strings"
	"testing"
)

func TestDynamicViewAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("dynamic.view", "view")
	buf := types.NewSlice(types.Types[types.TUINT8])
	for _, which := range []string{"wrong header", "missing bounds", "replacement", "address", "lost return", "extra result"} {
		t.Run(which, func(t *testing.T) {
			arg := types.NewField(pos, pkg.Lookup("s"), buf)
			sig := types.NewSignature(nil, []*types.Field{arg}, []*types.Field{types.NewField(pos, nil, buf)})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("View"), sig)
			x := ir.NewNameAt(pos, arg.Sym, buf)
			x.Class, x.Curfn, arg.Nname = ir.PPARAM, fn, x
			y := ir.NewNameAt(pos, pkg.Lookup("y"), buf)
			y.Class, y.Curfn = ir.PAUTO, fn
			s := ir.NewSliceExpr(pos, ir.OSLICE, x, nil, ir.NewInt(pos, 0), nil)
			s.SetType(buf)
			s.SetBounded(true)
			ret := ir.NewReturnStmt(pos, ir.Nodes{s})
			fn.Body = ir.Nodes{ret}
			if !validDynamicView(fn, false) {
				t.Fatal("rejected original projection")
			}
			if validDynamicView(fn, true) {
				t.Fatal("accepted length proof for a zero prefix")
			}
			switch which {
			case "wrong header":
				s.X = y
			case "missing bounds":
				s.SetBounded(false)
			case "replacement":
				fn.Body = ir.Nodes{ir.NewAssignStmt(pos, x, y), ret}
			case "address":
				x.SetAddrtaken(true)
			case "lost return":
				fn.Body = nil
			case "extra result":
				ret.Results = append(ret.Results, y)
			}
			if validDynamicView(fn, false) {
				t.Fatal("accepted changed projection")
			}
		})
	}
}

func TestDynamicViewSummary(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = new(ir.Package)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("dynamic.summary", "summary")
	word := types.Types[types.TINT]
	buf := types.NewSlice(word)
	input := types.NewField(pos, pkg.Lookup("s"), buf)
	other := types.NewField(pos, pkg.Lookup("t"), buf)
	index := types.NewField(pos, pkg.Lookup("i"), word)
	result := types.NewField(pos, nil, buf)
	for _, tc := range []struct {
		name   string
		params []*types.Field
		out    *types.Field
		mask   []byte
		valid  bool
	}{
		{"window", []*types.Field{input, index}, result, []byte{0}, true},
		{"second input", []*types.Field{input, other}, result, []byte{2}, true},
		{"no source", nil, result, nil, false},
		{"wrong source", []*types.Field{index, input}, result, []byte{0}, false},
		{"read only", []*types.Field{input, other}, result, []byte{1}, false},
		{"named result", []*types.Field{input}, other, []byte{0}, false},
		{"mismatched result", []*types.Field{input}, types.NewField(pos, nil, types.NewSlice(types.Types[types.TUINT8])), []byte{0}, false},
		{"missing bitmap", []*types.Field{input}, result, nil, false},
		{"trailing data", []*types.Field{input}, result, []byte{0, 0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sig := types.NewSignature(nil, tc.params, []*types.Field{tc.out})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("View"), sig)
			wire := trailer(len(tc.params), dynamicViewResult, tc.mask)
			err := ReadSummary(strings.NewReader(wire), fn)
			fact, ok := typecheck.Target.OwnershipSummaries[fn]
			if (err == nil) != tc.valid || ok != tc.valid || ok && (fact.Result != viewResult || fact.View != (ir.OwnershipView{Dynamic: true})) {
				t.Fatalf("valid=%t, fact=%+v: %v", tc.valid, fact, err)
			}
		})
	}
}
