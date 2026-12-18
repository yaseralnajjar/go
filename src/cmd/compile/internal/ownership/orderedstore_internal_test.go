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

// Model assignments to a scalar, a local array and a slice. Track which
// storage each source depends on and whether a check must precede the
// first write or stay at the individual store.
func FuzzParallelStore(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("storeorder.test", "storeorder")
	typ := types.Types[types.TINT]
	fn := ir.NewFunc(pos, pos, pkg.Lookup("F"), types.NewSignature(nil, nil, nil))
	a := ir.NewNameAt(pos, pkg.Lookup("a"), types.NewArray(typ, 4))
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(typ))
	a.Class, s.Class = ir.PAUTO, ir.PPARAM
	call := func() ir.Node {
		c := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		c.SetType(typ)
		return c
	}
	index := func(base, i ir.Node) *ir.IndexExpr {
		n := ir.NewIndexExpr(pos, base, i)
		n.SetType(typ)
		return n
	}
	f.Add([]byte{4, 1, 10})
	f.Add([]byte{1, 2, 5, 6, 8, 9})
	f.Add([]byte{10, 13})
	f.Add([]byte{1, 12})
	f.Add([]byte{17, 13, 33, 9, 65, 11})
	f.Add([]byte{145, 13, 33, 9, 65, 11})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 32 {
			return
		}
		i := ir.NewNameAt(pos, pkg.Lookup("i"), typ)
		i.Class = ir.PAUTO
		i.SetAddrtaken(data[0]&128 != 0)
		div := func() ir.Node {
			n := ir.NewBinaryExpr(pos, ir.ODIV, i, i)
			n.SetType(typ)
			return n
		}
		lhs, rhs := make(ir.Nodes, len(data)), make(ir.Nodes, len(data))
		var left, right, save []*ir.Node
		at := make([][]*ir.Node, len(data))
		var indexed, scalarWrite, arrayWrite, memoryWrite bool
		for k, b := range data {
			changed := scalarWrite || i.Addrtaken() && memoryWrite
			// Affected values must survive all stores. Other checks
			// belong to the corresponding individual store.
			expect := func(slot *ir.Node, affected, checked bool) {
				if affected {
					save = append(save, slot)
				} else if checked {
					at[k] = append(at[k], slot)
				}
			}
			var base ir.Node = a
			if b&16 != 0 {
				base = s
			}
			switch b & 3 {
			case 0:
				lhs[k] = i
			case 1:
				dst := index(base, i)
				lhs[k] = dst
				if b&32 != 0 {
					dst.Index = div()
				}
				expect(&dst.Index, changed, b&32 != 0)
			case 2:
				dst := index(base, call())
				lhs[k] = dst
				left = append(left, &dst.Index)
			case 3:
				lhs[k] = ir.BlankNode
			}
			switch b >> 2 & 3 {
			case 0:
				rhs[k] = i
				expect(&rhs[k], changed, false)
			case 1:
				rhs[k] = call()
				right = append(right, &rhs[k])
			case 2:
				if b&64 != 0 {
					rhs[k] = index(s, i)
				} else {
					rhs[k] = index(a, i)
				}
				expect(&rhs[k], changed || memoryWrite || b&64 == 0 && arrayWrite, true)
			case 3:
				rhs[k] = div()
				expect(&rhs[k], changed, true)
			}
			switch {
			case lhs[k] == i:
				scalarWrite = true
				if i.Addrtaken() {
					memoryWrite = true
				}
			case lhs[k].Op() == ir.OINDEX:
				indexed = true
				if base == a {
					arrayWrite = true
				} else {
					memoryWrite = true
				}
			}
		}
		as := ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		planner := storePlanner{fn: fn}
		plan, ok := planner.operands(as)
		if ok != indexed {
			t.Fatalf("planned %v, want %v", ok, indexed)
		}
		if !ok {
			return
		}
		if !slices.Equal(plan.calls, slices.Concat(left, right)) || !slices.Equal(plan.saved, save) {
			t.Fatal("incorrect call or snapshot order")
		}
		if !slices.EqualFunc(plan.at, at, slices.Equal[[]*ir.Node]) {
			t.Fatal("check crossed a store")
		}
	})
}
