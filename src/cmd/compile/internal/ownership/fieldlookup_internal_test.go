// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A key outside encoding/json exercises selection independently of
// the format's option names and the checked encoder.
func TestFieldLookup(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("field.lookup", "lookup")
	var fields []*types.Field
	add := func(name, tag string) {
		f := types.NewField(src.NoXPos, pkg.Lookup(name), types.Types[types.TINT])
		f.Note = tag
		fields = append(fields, f)
	}
	add("First", `wire:"number,y,x" json:"id"`)
	add("Second", `wire:"-"`)
	add("third", `wire:"invisible"`)
	add("Last", `wire:",x"`)
	rec := types.NewStruct(fields)
	types.CalcSize(rec)
	for _, tc := range []struct {
		spec string
		want []fieldInfo
	}{
		{"wire,x,y", []fieldInfo{{0, "number", 3}, {3, "Last", 1}}},
		{"wire,y,x", []fieldInfo{{0, "number", 3}, {3, "Last", 2}}},
		{"json", []fieldInfo{{0, "id", 0}, {1, "Second", 0}, {3, "Last", 0}}},
		{"wire,y", nil},
	} {
		lookup := fieldLookup{rec, tc.spec}
		got, err := lookup.fields()
		if (err != nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
			t.Errorf("spec %q: got %v, %v; want %v", tc.spec, got, err, tc.want)
		}
	}
}

// The final audit must inspect every return. Neither a local string
// binding nor a stale result certificate can stand in for a literal.
func TestLiteralTextTuple(t *testing.T) {
	initReleaseTestTypes()
	saved, pkg := typecheck.Target, types.LocalPkg
	defer func() { typecheck.Target, types.LocalPkg = saved, pkg }()
	typecheck.Target = ir.NewPackage(true)
	types.LocalPkg = types.NewPkg("literal.tuple", "tuple")
	pos := src.NoXPos
	str, word := types.Types[types.TSTRING], types.Types[types.TINT]
	result := types.NewField(pos, nil, str)
	sig := types.NewSignature(nil, nil, []*types.Field{result, types.NewField(pos, nil, word)})
	fn := ir.NewFunc(pos, pos, types.LocalPkg.Lookup("pair"), sig)
	ret := func(s string) *ir.ReturnStmt {
		return ir.NewReturnStmt(pos, ir.Nodes{
			ir.NewBasicLit(pos, str, constant.MakeString(s)),
			ir.NewBasicLit(pos, word, constant.MakeInt64(1)),
		})
	}
	last := ret("b")
	fn.Body = ir.Nodes{ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{ret("a")}, nil), last}
	if literalTextTuple(fn) {
		t.Fatal("accepted without a checked summary")
	}
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{})
	if !literalTextTuple(fn) {
		t.Fatal("rejected literal tuple")
	}
	last.Results[0] = ir.NewNameAt(pos, types.LocalPkg.Lookup("x"), str)
	if literalTextTuple(fn) {
		t.Fatal("accepted a dynamic result on the second return")
	}
	fn.Body[1] = ret("b")
	result.Sym = types.LocalPkg.Lookup("named")
	if literalTextTuple(fn) {
		t.Fatal("accepted a named result")
	}
	result.Sym = nil
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{Result: freshResult})
	if literalTextTuple(fn) {
		t.Fatal("accepted an untracked owner")
	}
}
