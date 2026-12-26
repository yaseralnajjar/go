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

func TestAppendReturnProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("append.proof", "proof")
	target := ir.NewPackage(true)
	p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewSlice(types.Types[types.TUINT8]))
	q := ir.NewNameAt(pos, pkg.Lookup("q"), p.Type())
	write := func(dst *ir.Name, i int64) ir.Node {
		return ir.NewAssignStmt(pos, ir.NewIndexExpr(pos, dst, ir.NewInt(pos, i)), ir.NewInt(pos, 42))
	}
	for _, tc := range []struct {
		name   string
		count  int64
		stores ir.Nodes
		valid  bool
	}{
		{"complete", 2, ir.Nodes{write(p, 0), write(p, 1)}, true},
		{"short", 1, ir.Nodes{write(p, 0)}, true},
		{"zero", 0, nil, false},
		{"negative", -1, nil, false},
		{"wide", 3, ir.Nodes{write(p, 0), write(p, 1), write(p, 2)}, false},
		{"short count", 1, ir.Nodes{write(p, 0), write(p, 1)}, false},
		{"omitted", 2, ir.Nodes{write(p, 0)}, false},
		{"duplicate", 2, ir.Nodes{write(p, 0), write(p, 0)}, false},
		{"different slice", 2, ir.Nodes{write(p, 0), write(q, 1)}, false},
		{"gap", 2, ir.Nodes{write(p, 0), write(p, 2)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ret := ir.NewReturnStmt(pos, ir.Nodes{ir.NewInt(pos, tc.count)})
			ret.SetInit(tc.stores)
			if got := validAppendReturn(target, p, 2, ret); got != tc.valid {
				t.Fatalf("valid = %v, want %v", got, tc.valid)
			}
		})
	}
}

func TestAppendForwardProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("append.forward", "forward")
	buf := types.NewSlice(types.Types[types.TUINT8])
	word := types.Types[types.TINT]
	p := ir.NewNameAt(pos, pkg.Lookup("p"), buf)
	q := ir.NewNameAt(pos, pkg.Lookup("q"), buf)
	for _, change := range []string{"unchanged", "missing", "wider", "readonly", "argument", "arity", "slice result", "wrong element", "deferred", "variadic", "extra write"} {
		t.Run(change, func(t *testing.T) {
			in, out := buf, word
			if change == "slice result" {
				out = buf
			}
			if change == "wrong element" {
				in = types.NewSlice(word)
			}
			params := []*types.Field{types.NewField(pos, p.Sym(), in)}
			results := []*types.Field{types.NewField(pos, nil, out)}
			fn := ir.NewFunc(pos, pos, pkg.Lookup(change), types.NewSignature(nil, params, results))
			fact := ir.OwnershipSummary{AppendWriter: true, MinLength: 2}
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{p})
			call.SetType(out)
			ret := ir.NewReturnStmt(pos, ir.Nodes{call})
			switch change {
			case "missing":
				fact.AppendWriter = false
			case "wider":
				fact.MinLength++
			case "readonly":
				fact.ReadOnly = []byte{1}
			case "argument":
				call.Args[0] = q
			case "arity":
				call.Args = nil
			case "deferred":
				call.GoDefer = true
			case "variadic":
				call.IsDDD = true
			case "extra write":
				ret.SetInit(ir.Nodes{ir.NewAssignStmt(pos, p, q)})
			}
			target := ir.NewPackage(true)
			saveSummary(target, fn, fact)
			if got := validAppendReturn(target, p, 2, ret); got != (change == "unchanged") {
				t.Fatalf("valid = %v", got)
			}
		})
	}
}
