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

// Each array starts with one different materialized row. The row must
// arrive at precisely the arrays reachable from its origin, even when
// the last move in source order supplies the first move on a backedge.
func TestRecordJoinPaths(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.join", "join")
	old := types.LocalPkg
	types.LocalPkg = pkg
	defer func() { types.LocalPkg = old }()
	word := types.Types[types.TINT]
	field := types.NewField(pos, pkg.Lookup("n"), word)
	row := types.NewStruct([]*types.Field{field, types.NewField(pos, pkg.Lookup("p"), types.NewPtr(word))})
	const n = 3
	array := types.NewArray(row, 1<<16)
	types.CalcSize(array)
	key := recordKey{field: field}
	index := func(i int) recordKey { return recordKey{index: int64(i * 27001)} }
	for mask := range 1 << (n * n) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), types.NewSignature(nil, nil, nil))
		fn.Dcl = make([]*ir.Name, 0, n*n)
		var nodes [n]*localRecord
		var path [n][n]bool
		for i := range n {
			r := newRecord(nil, ir.NewBlockStmt(pos, nil))
			nodes[i] = r
			child := newRecord(r, r.birth)
			r.children[index(i)] = child
			child.fields[key] = fn.NewLocal(pos, pkg.Lookup("input"), word)
			path[i][i] = true
		}
		var joins recordJoins
		for i := range n {
			for j := range n {
				if mask>>(i*n+j)&1 != 0 {
					path[i][j] = true
					edge := recordEdge{nodes[j], nodes[i], array}
					joins = append(joins, &recordStore{block: ir.NewBlockStmt(pos, nil), edges: []recordEdge{edge}})
				}
			}
		}
		for k := range n {
			for i := range n {
				for j := range n {
					path[i][j] = path[i][j] || path[i][k] && path[k][j]
				}
			}
		}
		ir.WithFunc(fn, func() { joins.lower(fn, nil) })
		var seen ir.NameSet
		for j, r := range nodes {
			for i := range n {
				c := r.children[index(i)]
				if (c != nil) != path[i][j] {
					t.Fatalf("graph %b: path %d to %d should be %v", mask, i, j, path[i][j])
				}
				if c != nil {
					slot := c.fields[key]
					if c.parent != r || slot == nil || seen.Has(slot) {
						t.Fatalf("graph %b: invalid slot for %d at %d", mask, i, j)
					}
					seen.Add(slot)
				}
			}
		}
	}
}
