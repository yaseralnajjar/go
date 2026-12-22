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

// Compare a chain of reborrows with direct indexing of the same table.
// A pointer observation anywhere in the chain must prevent replacement.
func FuzzCellBindings(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.cells", "cells")
	word := types.Types[types.TINT]
	array := types.NewArray(types.NewArray(word, 3), 2)
	sig := types.NewSignature(nil, nil, nil)
	for i := range 16 {
		f.Add(int8(1), int8(2), byte(i))
	}
	f.Add(int8(-1), int8(0), byte(0))
	f.Add(int8(1), int8(3), byte(0))
	f.Fuzz(func(t *testing.T, row, col int8, mode byte) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), sig)
		local := func(name string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			return x
		}
		slot := ir.NewNameAt(pos, pkg.Lookup("table"), array)
		slot.Class = ir.PEXTERN
		p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewPtr(array))
		p.Class = ir.PEXTERN
		root := &cellOwner{root: p}
		bindings := cellBindings{p: {owner: root}}
		load := func(x *ir.Name) *ir.StarExpr {
			v := ir.NewStarExpr(pos, x)
			v.SetType(x.Type().Elem())
			v.SetTypecheck(1)
			return v
		}
		indices := []int8{row, col}
		names := []*ir.Name{p}
		for depth, index := range indices {
			v := load(names[len(names)-1])
			var subscript ir.Node = ir.NewInt(pos, int64(index))
			dynamic := mode&(1<<depth) != 0
			if dynamic {
				subscript = local("i", word)
			}
			at := ir.NewIndexExpr(pos, v, subscript)
			at.SetType(v.Type().Elem())
			at.SetTypecheck(1)
			addr := ir.NewAddrExpr(pos, at)
			b := bindings.source(addr)
			valid := !dynamic && index >= 0 && int64(index) < v.Type().NumElem()
			if !valid {
				if b.owner != nil {
					t.Fatal("accepted a variable or out-of-bounds index")
				}
				return
			}
			if b.owner != root {
				t.Fatal("lost the original owner")
			}
			q := local("q", addr.Type())
			bindings[q] = b
			names = append(names, q)
			if mode&4 != 0 {
				r := local("r", q.Type())
				bindings[r] = bindings.source(q)
				names = append(names, r)
			}
		}
		ret := ir.NewReturnStmt(pos, []ir.Node{load(names[len(names)-1])})
		fn.Body = ir.Nodes{ret}
		bindings.inspect(fn)
		if root.invalid {
			t.Fatal("reading a value exposed its address")
		}
		if mode&8 != 0 {
			bindings.inspect(names[int(mode>>4)%len(names)])
			if !root.invalid {
				t.Fatal("pointer use did not invalidate the owner")
			}
			return
		}
		root.storage = slot
		bindings.rewrite(fn)
		x := ret.Results[0]
		for depth := len(indices) - 1; depth >= 0; depth-- {
			at, ok := x.(*ir.IndexExpr)
			if !ok || ir.Int64Val(at.Index) != int64(indices[depth]) {
				t.Fatalf("wrong index at depth %d", depth)
			}
			x = at.X
		}
		if x != slot {
			t.Fatal("wrong backing storage")
		}
	})
}
