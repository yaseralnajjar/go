// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"testing"
)

// Vary each cursor, both projections and the conditional update.
// Derive validity from the chosen destinations, independently of
// how a write is encoded or nested in the IR. Failed proofs must
// leave every bounds check intact.
func FuzzFilterStep(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("filter.test", "filter")
	word := types.Types[types.TINT]
	buf := types.NewSlice(word)
	f.Add(byte(0), []byte{})
	f.Add(byte(0), []byte{2, 6, 10, 14})
	f.Add(byte(2), []byte{1, 2, 4})
	f.Fuzz(func(t *testing.T, flags byte, writes []byte) {
		if len(writes) > 16 {
			return
		}
		s := ir.NewNameAt(pos, pkg.Lookup("s"), buf)
		other := ir.NewNameAt(pos, pkg.Lookup("other"), buf)
		i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
		j := ir.NewNameAt(pos, pkg.Lookup("j"), word)
		temp := ir.NewNameAt(pos, pkg.Lookup("temp"), word)
		source := func(bit byte) *ir.Name {
			if flags&bit != 0 {
				return other
			}
			return s
		}
		cursor := func(bit byte) *ir.Name {
			if flags&bit != 0 {
				return j
			}
			return i
		}
		at := ir.NewIndexExpr(pos, source(1), cursor(2))
		store := ir.NewAssignStmt(pos, at, temp)
		step := ir.NewAssignOpStmt(pos, ir.OADD, cursor(4), ir.NewInt(pos, 1+int64(flags>>3&1)))
		test := ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{store, step}, nil)
		tail := ir.NewSliceExpr(pos, ir.OSLICE, source(16), cursor(32), nil, nil)
		clear := ir.NewUnaryExpr(pos, ir.OCLEAR, tail)
		head := ir.NewSliceExpr(pos, ir.OSLICE, source(64), nil, cursor(128), nil)
		ret := ir.NewReturnStmt(pos, ir.Nodes{head})
		valid := flags == 0
		for _, b := range writes {
			x := [4]*ir.Name{i, j, temp, temp}[b&3]
			valid = valid && b&3 >= 2
			var as ir.Node
			switch b >> 2 & 3 {
			case 0:
				as = ir.NewAssignStmt(pos, x, temp)
			case 1:
				as = ir.NewAssignOpStmt(pos, ir.OADD, x, ir.NewInt(pos, 1))
			case 2:
				as = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{temp, x}, ir.Nodes{x, temp})
			case 3:
				as = ir.NewRangeStmt(pos, x, nil, ir.NewInt(pos, 1), nil, false)
			}
			if b&16 != 0 {
				as = ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{as}, nil)
			}
			test.PtrInit().Append(as)
		}
		got := filterStep(ir.Nodes{test}, ir.Nodes{clear, ret}, s, i, j)
		if got != valid || at.Bounded() != valid || tail.Bounded() != valid || head.Bounded() != valid {
			t.Fatalf("flags=%08b writes=%x: accepted %t, bounds %t %t %t, want %t", flags, writes, got, at.Bounded(), tail.Bounded(), head.Bounded(), valid)
		}
	})
}
