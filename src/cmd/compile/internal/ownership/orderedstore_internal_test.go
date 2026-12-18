// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Model parallel assignments to i and a[i]. Keep the expected evaluation
// phases separate so that a call cannot pass another call or a fault,
// and an earlier write to i cannot change a later destination.
func FuzzParallelStore(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("storeorder.test", "storeorder")
	typ := types.Types[types.TINT]
	fn := ir.NewFunc(pos, pos, pkg.Lookup("F"), types.NewSignature(nil, nil, nil))
	a := ir.NewNameAt(pos, pkg.Lookup("a"), types.NewArray(typ, 4))
	a.Class = ir.PAUTO
	call := func() ir.Node {
		c := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		c.SetType(typ)
		return c
	}
	index := func(i ir.Node) *ir.IndexExpr {
		n := ir.NewIndexExpr(pos, a, i)
		n.SetType(typ)
		return n
	}
	f.Add([]byte{4, 1, 10})
	f.Add([]byte{1, 2, 5, 6, 8, 9})
	f.Add([]byte{10, 13})
	f.Add([]byte{1, 12})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 32 {
			return
		}
		i := ir.NewNameAt(pos, pkg.Lookup("i"), typ)
		i.Class = ir.PAUTO
		i.SetAddrtaken(data[0]&16 != 0)
		lhs, rhs := make(ir.Nodes, len(data)), make(ir.Nodes, len(data))
		var left, right, loads, indices, save []*ir.Node
		var indexed, written, barrier bool
		for k, b := range data {
			switch b & 3 {
			case 0:
				lhs[k] = i
			case 1:
				dst := index(i)
				lhs[k] = dst
				if written || i.Addrtaken() {
					indices = append(indices, &dst.Index)
				}
			case 2:
				dst := index(call())
				lhs[k] = dst
				left = append(left, &dst.Index)
			case 3:
				lhs[k] = ir.BlankNode
			}
			switch b >> 2 & 3 {
			case 0:
				rhs[k] = i
				save = append(save, &rhs[k])
			case 1:
				rhs[k] = call()
				right = append(right, &rhs[k])
			case 2:
				rhs[k] = index(i)
				loads = append(loads, &rhs[k])
				if k != 0 && !indexed {
					barrier = true
				}
			case 3:
				div := ir.NewBinaryExpr(pos, ir.ODIV, i, i)
				div.SetType(typ)
				rhs[k] = div
				loads = append(loads, &rhs[k])
				if k != 0 {
					barrier = true
				}
			}
			written = written || lhs[k] == i
			indexed = indexed || lhs[k].Op() == ir.OINDEX
		}
		as := ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		slots, ok := parallelStoreOperands(as)
		want := slices.Concat(left, right, loads, indices, save)
		if barrier || !indexed {
			if ok || len(slots) != 0 {
				t.Fatal("staged an incomplete assignment")
			}
		} else if !ok || !slices.Equal(slots, want) {
			t.Fatalf("got %v, %v; want %v, true", slots, ok, want)
		}
	})
}
