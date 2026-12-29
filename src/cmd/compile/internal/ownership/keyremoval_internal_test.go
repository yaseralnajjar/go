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

// Simulate possible membership forward, independently of the reverse
// search from the free. Each byte describes an operation and a possible
// second successor. The fallthrough edge keeps every point reachable.
func FuzzKeyRemoval(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{1, 2, 6})
	f.Add([]byte{1, 3, 1})
	f.Add([]byte{1 | 16, 2, 4})
	f.Add([]byte{7, 4, 5})
	f.Add([]byte{2, 7, 3, 6 | 8})
	pos := src.NoXPos
	pkg := types.NewPkg("key.removal", "removal")
	ptr := types.NewPtr(types.Types[types.TINT64])
	table := types.NewMap(ptr, types.Types[types.TINT])
	p := ir.NewNameAt(pos, pkg.Lookup("p"), ptr)
	q := ir.NewNameAt(pos, pkg.Lookup("q"), ptr)
	m := ir.NewNameAt(pos, pkg.Lookup("m"), table)
	n := ir.NewNameAt(pos, pkg.Lookup("n"), table)
	index := func() *ir.IndexExpr {
		v := ir.NewIndexExpr(pos, m, p)
		v.SetOp(ir.OINDEXMAP)
		v.SetType(table.Elem())
		return v
	}
	// Deliberately leave Assigned unset on the store. Its enclosing
	// statement must still rule out a read-only access.
	ops := []ir.Node{
		ir.NewUnaryExpr(pos, ir.OLEN, m),
		ir.NewAssignStmt(pos, index(), ir.NewInt(pos, 1)),
		ir.NewCallExpr(pos, ir.ODELETE, nil, ir.Nodes{m, p}),
		ir.NewUnaryExpr(pos, ir.OCLEAR, m),
		ir.NewCallExpr(pos, ir.ODELETE, nil, ir.Nodes{m, q}),
		ir.NewUnaryExpr(pos, ir.OCLEAR, n),
		auditRuntimeCall("observe", index()),
		auditRuntimeCall("insert", m, p),
	}
	free := auditRuntimeCall("ownershipFree", p, ir.NewUintptr(pos, 8))
	f.Fuzz(func(t *testing.T, code []byte) {
		if len(code) > 30 {
			return
		}
		size := len(code) + 1
		g := newForwardGraph()
		g.uses[m], g.uses[p] = nil, nil
		points := make([]flowPoint, size)
		for i := range points {
			stmt := ir.Node(free)
			if i < len(code) {
				b := code[i]
				stmt = ops[b&7]
				g.edge(&points[i], &points[i+1])
				if target := int(b >> 3); target < size {
					g.edge(&points[i], &points[target])
				}
			}
			g.forward.stmt[&points[i]] = stmt
			g.record(&points[i], stmt)
		}
		var present [31]bool
		for pass := 0; pass < size; pass++ {
			for i, b := range code {
				switch b & 7 {
				case 1, 7:
				case 2, 3:
					continue
				default:
					if !present[i] {
						continue
					}
				}
				present[i+1] = true
				if target := int(b >> 3); target < size {
					present[target] = true
				}
			}
		}
		want := !present[len(code)]
		if got := keyRemoved(g, m, p); got != want {
			t.Fatalf("program %x: removed %v, want %v", code, got, want)
		}
	})
}

// A lookup in a table of pointers can expose the payload of a borrowed
// entry. Only the copy from an identity-key table counts as a pure query.
func TestMapLookupAccess(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("map.access", "access")
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	for _, typ := range []*types.Type{types.NewMap(ptr, word), types.NewMap(word, ptr)} {
		m := ir.NewNameAt(pos, pkg.Lookup("m"), typ)
		k := ir.NewNameAt(pos, pkg.Lookup("k"), typ.Key())
		idx := ir.NewIndexExpr(pos, m, k)
		idx.SetOp(ir.OINDEXMAP)
		idx.SetType(typ.Elem())
		g := newForwardGraph()
		g.uses[m] = nil
		query := new(flowPoint)
		g.record(query, idx)
		if query.accessesTable(m) != typ.Elem().IsPtr() {
			t.Fatalf("incorrect lookup classification for %v", typ)
		}
		store := new(flowPoint)
		g.record(store, ir.NewAssignStmt(pos, idx, ir.NewNameAt(pos, pkg.Lookup("v"), typ.Elem())))
		if !store.accessesTable(m) {
			t.Fatalf("store to %v classified as a query", typ)
		}
	}
}
