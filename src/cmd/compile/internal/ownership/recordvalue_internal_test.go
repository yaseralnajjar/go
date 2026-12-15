// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Compare sparse tree updates with a simultaneous assignment on an
// array of identities. A rejection must leave every path unchanged.
func FuzzRecordPermutation(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.permute", "permute")
	word := types.Types[types.TINT]
	elem := types.NewArray(types.NewPtr(word), 2)
	types.CalcSize(elem)
	array := types.NewArray(elem, 8)
	types.CalcSize(array)
	for _, b := range [][]byte{{1, 16}, {1, 18, 32}, {1, 0}, {0, 16}, {1, 18, 35, 52, 69, 86, 103, 112}} {
		f.Add(b, uint8(0), uint8(0))
		f.Add(b, uint8(1), uint8(2))
	}
	f.Fuzz(func(t *testing.T, data []byte, moved, addressed uint8) {
		if len(data) < 2 || len(data) > 8 {
			return
		}
		root := ir.NewNameAt(pos, pkg.Lookup("a"), array)
		tree := newRecord(nil, nil)
		records := localRecords{root: tree}
		var paths [8]*localRecord
		var slots [8]ir.Node
		for i := range paths {
			key := recordKey{index: int64(i)}
			x := ir.NewIndexExpr(pos, root, ir.NewBasicLit(pos, word, constant.MakeInt64(int64(i))))
			x.SetType(elem)
			slots[i] = x
			if moved&(1<<i) == 0 {
				r := newRecord(tree, nil)
				leaf := ir.NewNameAt(pos, pkg.Lookup("v"), elem.Elem())
				leaf.SetAddrtaken(addressed&(1<<i) != 0)
				r.fields[recordKey{}] = leaf
				paths[i] = r
			}
			tree.children[key] = paths[i]
		}
		want := paths
		var lhs, rhs ir.Nodes
		var left, right uint8
		valid := true
		for _, pair := range data {
			i, j := pair>>4&7, pair&7
			lhs = append(lhs, slots[i])
			rhs = append(rhs, slots[j])
			if left&(1<<i) != 0 || right&(1<<j) != 0 {
				valid = false
			}
			left |= 1 << i
			right |= 1 << j
			want[i] = paths[j]
		}
		valid = valid && (left|right)&(moved|addressed) == 0
		if valid {
			for i := range want {
				if (right&^left)&(1<<i) != 0 {
					want[i] = nil
				}
			}
		}
		if !valid {
			want = paths
		}
		as := ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		displaced, ok := records.assignRecords(as)
		if ok != valid {
			t.Fatalf("unexpected decision for %x, moved %x, addressed %x", data, moved, addressed)
		}
		var retired uint8
		for _, old := range displaced {
			idx := slices.Index(paths[:], old)
			if idx < 0 || old == nil || old.parent != nil || retired&(1<<idx) != 0 {
				t.Fatal("invalid or repeated retirement")
			}
			retired |= 1 << idx
		}
		if valid && retired != left&^right || !valid && retired != 0 {
			t.Fatalf("retired %08b for %x", retired, data)
		}
		for i, r := range want {
			got, ok := tree.children[recordKey{index: int64(i)}]
			if !ok || got != r || got != nil && got.parent != tree {
				t.Fatalf("incorrect path at %d", i)
			}
		}
	})
}

// FuzzRecordForest checks simultaneous moves between roots and their
// pointer fields. Model stores by slot number, independent of the parent
// links. After the stores, every object must be reachable exactly once
// from either a live root or a displaced root awaiting cleanup.
func FuzzRecordForest(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.forest", "forest")
	node := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Node")))
	ptr := types.NewPtr(node)
	field := types.NewField(pos, pkg.Lookup("Next"), ptr)
	node.SetUnderlying(types.NewStruct([]*types.Field{field}))
	types.CalcSize(node)
	key := recordKey{field: field}

	for _, moves := range [][]byte{
		{0x01, 0x82},             // displace root and update old root
		{0x30, 0x01, 0x82},       // keep old root
		{0x89, 0x98},             // swap children
		{0x80, 0x12},             // self-link
		{0x81, 0x92, 0xa0},       // cycle of three
		{0x10, 0x28},             // move both parent and child
		{0x81, 0x92, 0xa3, 0xb4}, // chain
	} {
		f.Add(moves, uint8(0xff))
		f.Add(moves, uint8(0))
	}
	f.Fuzz(func(t *testing.T, moves []byte, children uint8) {
		if len(moves) < 2 || len(moves) > 16 {
			return
		}
		var slots [16]ir.Node
		var initial [16]*localRecord
		records := make(localRecords)
		for i := range 8 {
			root := ir.NewNameAt(pos, pkg.Lookup("v"), ptr)
			x := ir.NewSelectorExpr(pos, ir.ODOTPTR, root, field.Sym)
			x.Selection = field
			x.SetType(ptr)
			slots[i], slots[i+8] = root, x
			r := newRecord(nil, nil)
			initial[i], records[root] = r, r
			if children&(1<<i) != 0 {
				initial[i+8] = newRecord(r, nil)
				r.children[key] = initial[i+8]
			}
		}

		want := initial
		var lhs, rhs ir.Nodes
		var read, written [16]bool
		valid := true
		for _, m := range moves {
			i, j := m>>4, m&15
			lhs, rhs = append(lhs, slots[i]), append(rhs, slots[j])
			if written[i] || read[j] || initial[j] == nil {
				valid = false
			}
			written[i], read[j] = true, true
			want[j] = nil
		}
		var retired []*localRecord
		for _, m := range moves {
			i, j := m>>4, m&15
			if read[j^8] {
				valid = false
			}
			want[i] = initial[j]
			if !read[i] && initial[i] != nil {
				retired = append(retired, initial[i])
			}
		}
		if valid {
			seen := make(map[*localRecord]bool)
			for _, p := range append(slices.Clone(want[:8]), retired...) {
				for p != nil {
					if seen[p] {
						t.Fatal("duplicate object in reference forest")
					}
					seen[p] = true
					i := slices.Index(initial[:8], p)
					if i < 0 {
						break
					}
					p = want[i+8]
				}
			}
			for _, p := range initial {
				if p != nil && !seen[p] {
					valid = false
				}
			}
		}
		if !valid {
			want, retired = initial, nil
		}
		got, ok := records.assignRecords(ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs))
		if ok != valid || !slices.Equal(got, retired) {
			t.Fatalf("moves %x children %08b: ok %v, displaced %v, want %v, %v", moves, children, ok, got, valid, retired)
		}
		for _, p := range got {
			if p.parent != nil {
				t.Fatal("displaced tree still attached")
			}
		}
		for i := range 8 {
			root := records[slots[i].(*ir.Name)]
			next := initial[i].children[key]
			if root != want[i] || root != nil && root.parent != nil || next != want[i+8] || next != nil && next.parent != initial[i] {
				t.Fatalf("incorrect root or child %d", i)
			}
		}
	})
}
