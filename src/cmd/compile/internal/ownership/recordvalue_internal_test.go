// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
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
		valid = valid && left == right && left&(moved|addressed) == 0
		if !valid {
			want = paths
		}
		as := ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		if records.permute(as) != valid {
			t.Fatalf("unexpected decision for %x, moved %x, addressed %x", data, moved, addressed)
		}
		for i, r := range want {
			got, ok := tree.children[recordKey{index: int64(i)}]
			if !ok || got != r || got != nil && got.parent != tree {
				t.Fatalf("incorrect path at %d", i)
			}
		}
	})
}
