// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"fmt"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Both programs assign to each index twice and read it once. Separating
// definitions from uses makes many indices live at the same point.
func BenchmarkArrayIndexWidth(b *testing.B) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.benchwidth", "benchwidth")
	word := types.Types[types.TINT]
	array := types.NewArray(word, 2)
	types.CalcSize(array)
	for _, count := range []int{32, 128, 512} {
		for _, layout := range []string{"adjacent", "separated"} {
			b.Run(fmt.Sprintf("%s/%d", layout, count), func(b *testing.B) {
				fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
				x := ir.NewNameAt(pos, pkg.Lookup("x"), array)
				x.Class, x.Curfn = ir.PAUTO, fn
				var stores, updates ir.Nodes
				var uses []*ir.IndexExpr
				for k := range count {
					i := ir.NewNameAt(pos, pkg.Lookup(fmt.Sprint("i", k)), word)
					i.Class, i.Curfn = ir.PAUTO, fn
					init := ir.NewAssignStmt(pos, i, indexInt(1))
					init.Def, i.Defn = true, init
					at := ir.NewIndexExpr(pos, x, i)
					at.SetType(word)
					uses = append(uses, at)
					store := ir.NewAssignStmt(pos, at, indexInt(1))
					update := ir.NewAssignStmt(pos, i, indexInt(2))
					fn.Body.Append(init)
					if layout == "adjacent" {
						fn.Body.Append(store, update)
					} else {
						stores.Append(store)
						updates.Append(update)
					}
				}
				fn.Body.Append(stores...)
				fn.Body.Append(updates...)
				b.ReportAllocs()
				for b.Loop() {
					for _, at := range uses {
						at.SetBounded(false)
					}
					resolveIndexNames(fn, nil)
					for _, at := range uses {
						if !at.Bounded() {
							b.Fatal("lost array bound")
						}
					}
				}
			})
		}
	}
}
