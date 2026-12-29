// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"strconv"
	"testing"
)

// Keep the whole chain live. One arm reads each generation in order.
// The other writes the deepest copy. The writes belong to every
// ancestor but their representation should not grow with chain depth.
func BenchmarkBorrowStore(b *testing.B) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("bench.store", "store")
	word := types.Types[types.TINT]
	for _, n := range []int{8, 32, 128, 512} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			fn := pointerChain(pkg, n)
			flag := ir.NewNameAt(pos, pkg.Lookup("flag"), types.Types[types.TBOOL])
			flag.Class, flag.Curfn = ir.PPARAM, fn
			deref := func(i int) ir.Node {
				x := ir.NewStarExpr(pos, fn.Dcl[i])
				x.SetType(word)
				return x
			}
			var reads, writes ir.Nodes
			for i := 0; i < n; i++ {
				reads.Append(ir.NewAssignStmt(pos, ir.BlankNode, deref(i)))
				writes.Append(ir.NewAssignStmt(pos, deref(n), ir.NewInt(pos, int64(i))))
			}
			reads.Append(ir.NewAssignStmt(pos, ir.BlankNode, deref(n)))
			fn.Body.Append(ir.NewIfStmt(pos, flag, reads, writes))
			ck := checker{fn: fn}
			b.ReportAllocs()
			for b.Loop() {
				if m := len(ck.inferReborrows()); m != n {
					b.Fatalf("got %d loans, want %d", m, n)
				}
			}
		})
	}
}
