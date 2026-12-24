// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"math"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestStrideProofOperands(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("ownership.stride", "stride")
	pos := src.NoXPos
	slice := types.NewSlice(types.Types[types.TINT])
	dst := ir.NewNameAt(pos, pkg.Lookup("dst"), slice)
	input := ir.NewNameAt(pos, pkg.Lookup("input"), slice)
	other := ir.NewNameAt(pos, pkg.Lookup("other"), slice)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("write"), types.NewSignature(nil, nil, nil))
	fact := ir.OwnershipSummary{Stride: 3}
	p := contractProof{target: fn, argument: dst, source: input}
	for i, args := range []ir.Nodes{{dst, input}, {other, input}, {dst, other}, {input, dst}, {dst}, {dst, input, other}, nil} {
		if p.matches(fn, fact, args) != (i == 0) {
			t.Errorf("operands %d", i)
		}
	}
}

func FuzzStrideIndex(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.stride", "stride")
	word := types.Types[types.TINT]
	key := ir.NewNameAt(pos, pkg.Lookup("i"), word)
	integer := func(v int64) ir.Node { return ir.NewBasicLit(pos, word, constant.MakeInt64(v)) }
	for _, k := range []int64{-1, 0, 1, 2, 3, 128, 129, math.MaxInt64} {
		for _, j := range []int64{-1, 0, k - 1, k} {
			f.Add(k, j, int64(3), false)
		}
	}
	f.Fuzz(func(t *testing.T, k, j, n int64, swap bool) {
		var x, y ir.Node = key, integer(k)
		if swap {
			x, y = y, x
		}
		prod := ir.NewBinaryExpr(pos, ir.OMUL, x, y)
		prod.SetType(word)
		expr := ir.NewBinaryExpr(pos, ir.OADD, prod, integer(j))
		expr.SetType(word)
		got, width := strideIndex(expr)
		want := 2 <= k && k <= maxStride && j >= 0 && j < k
		if (got != nil) != want || want && (got != key || width != k) {
			t.Fatalf("index %d*i+%d, inferred width %d", k, j, width)
		}
		if want && n >= k {
			last := n/k - 1
			if last > (n-1-j)/k {
				t.Fatalf("index exceeds destination of length %d", n)
			}
		}
	})
}

func TestBoundedWriterProofOperands(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("ownership.bounded", "bounded")
	pos := src.NoXPos
	dst := ir.NewNameAt(pos, pkg.Lookup("dst"), types.NewSlice(types.Types[types.TUINT8]))
	base := ir.NewNameAt(pos, pkg.Lookup("base"), types.Types[types.TINT])
	value := ir.NewNameAt(pos, pkg.Lookup("value"), types.Types[types.TINT])
	fn := ir.NewFunc(pos, pos, pkg.Lookup("encode"), types.NewSignature(nil, nil, nil))
	fact := ir.OwnershipSummary{AppendWriter: true, MinLength: 65, IntRange: &ir.OwnershipRange{Param: 2, Low: 2, High: 36}}
	p := contractProof{target: fn, argument: dst, operand: base}
	args := ir.Nodes{dst, value, base}
	if !p.matches(fn, fact, args) {
		t.Fatal("lost valid combined proof")
	}
	for i, changed := range []ir.Nodes{{dst, base, value}, {dst, value}, {nil, value, base}, nil} {
		if p.matches(fn, fact, changed) {
			t.Errorf("accepted changed operands %d", i)
		}
	}
	for _, missing := range []ir.OwnershipSummary{{IntRange: fact.IntRange}, {MinLength: 65}, {Stride: 2}} {
		if p.matches(fn, missing, args) {
			t.Errorf("accepted incomplete contract %+v", missing)
		}
	}
}
