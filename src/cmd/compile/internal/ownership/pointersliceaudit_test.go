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

func TestPointerSliceAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("pointer.slice.audit", "audit")
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), sig)
	local := func(name string, typ *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		x.Class, x.Curfn = ir.PAUTO, fn
		return x
	}
	call := func(name string, args ...ir.Node) *ir.CallExpr {
		f := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(name), sig)
		return ir.NewCallExpr(pos, ir.OCALLFUNC, f.Nname, args)
	}
	ptr := types.NewPtr(types.Types[types.TUINT8])
	s := local("s", types.NewSlice(ptr))
	p := local("p", ptr)
	base := types.NewField(pos, pkg.Lookup("base"), ptr)
	size := types.NewField(pos, pkg.Lookup("bytes"), types.Types[types.TUINTPTR])
	record := local("record", types.NewStruct([]*types.Field{base, size}))
	record.SetAutoTemp(true)
	field := func(f *types.Field) *ir.SelectorExpr {
		x := ir.NewSelectorExpr(pos, ir.ODOT, record, f.Sym)
		x.Selection = f
		x.SetType(f.Type)
		return x
	}
	data := field(base)
	release := call("ownershipFree", data, field(size))
	test := ir.NewBinaryExpr(pos, ir.ONE, data, ir.NewNilExpr(pos, ptr))
	backing := ir.NewIfStmt(pos, test, ir.Nodes{release}, nil)
	drain := call("ownershipDropPointers", s, ir.NewUintptr(pos, 1))
	wrong := call("ownershipDropPointers", s, ir.NewUintptr(pos, 2))
	birth := ir.NewAssignStmt(pos, s, nil)
	seed := ir.NewAssignStmt(pos, record, nil)
	app := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{s, p})
	app.SetType(s.Type())
	push := ir.NewAssignStmt(pos, s, app)
	clear := ir.NewAssignStmt(pos, p, ir.NewNilExpr(pos, ptr))
	q := local("q", ptr)
	index := ir.NewInt(pos, 0)
	index.SetType(types.Types[types.TINT])
	store := call("ownershipReplacePointer", s, index, q, ir.NewUintptr(pos, 1))
	wrongSize := call("ownershipReplacePointer", s, index, q, ir.NewUintptr(pos, 8))
	reset := ir.NewAssignStmt(pos, q, ir.NewNilExpr(pos, ptr))
	ret := ir.NewReturnStmt(pos, nil)
	exit := ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{ret}, nil)
	previous := typecheck.Target
	defer func() { typecheck.Target = previous }()
	typecheck.Target = &ir.Package{OwnershipAppends: map[*ir.CallExpr]*ir.Name{app: record}}
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"replace", ir.Nodes{birth, seed, push, clear, store, reset, drain, backing}, true},
		{"wrong replacement width", ir.Nodes{birth, seed, push, clear, wrongSize, reset, drain, backing}, false},
		{"uncleared replacement", ir.Nodes{birth, seed, push, clear, store, drain, backing}, false},
		{"replacement clears another slot", ir.Nodes{birth, seed, push, clear, store, clear, drain, backing}, false},
		{"late replacement", ir.Nodes{birth, seed, push, clear, drain, backing, store, reset}, false},
		{"transfer", ir.Nodes{birth, seed, push, clear, drain, backing, ret}, true},
		{"empty", ir.Nodes{birth, seed, drain, backing}, true},
		{"missing seed", ir.Nodes{birth, push, clear, drain, backing}, false},
		{"uncleared", ir.Nodes{birth, seed, push, drain, backing}, false},
		{"missing drain", ir.Nodes{birth, seed, backing}, false},
		{"missing backing", ir.Nodes{birth, seed, drain}, false},
		{"wrong width", ir.Nodes{birth, seed, wrong, backing}, false},
		{"duplicate backing", ir.Nodes{birth, seed, drain, backing, backing}, false},
		{"duplicate drain", ir.Nodes{birth, seed, drain, drain, backing}, false},
		{"lost on return", ir.Nodes{birth, seed, exit, drain, backing}, false},
		{"after drop", ir.Nodes{birth, seed, drain, backing, push, clear}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			problem := verifyPointerSlices(fn, map[*ir.Name]*ir.Name{s: record})
			if (problem == "") != tc.valid {
				t.Fatalf("valid=%v, diagnostic %q", tc.valid, problem)
			}
		})
	}
}
