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

// Compare every inferred ceiling with ordinary signed Go arithmetic,
// including wraparound before a clamp or a multiplication.
func FuzzCountLimit(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT]
	x := ir.NewNameAt(pos, types.NewPkg("ownership.count", "count").Lookup("n"), word)
	for _, n := range []int64{math.MinInt64, -1, 0, 1, 1 << 48, math.MaxInt64} {
		f.Add(n, int64(0), int64(64), []byte{1, 0, 2})
		f.Add(n, int64(-1), int64(2), []byte{6, 5, 0})
	}
	f.Fuzz(func(t *testing.T, n, a, b int64, ops []byte) {
		input := n
		var node ir.Node = x
		for i, op := range ops[:min(len(ops), 24)] {
			v := []int64{a, b, 0, math.MaxInt64}[int(op>>2)%4]
			var rhs ir.Node = ir.NewBasicLit(pos, word, constant.MakeInt64(v))
			if op&16 != 0 {
				rhs, v = x, input
			}
			switch op & 3 {
			case 0:
				node = ir.NewCallExpr(pos, ir.OMIN, nil, ir.Nodes{node, rhs})
				n = min(n, v)
			case 1:
				node = ir.NewCallExpr(pos, ir.OMAX, nil, ir.Nodes{node, rhs})
				n = max(n, v)
			case 2:
				node = ir.NewBinaryExpr(pos, ir.OMUL, node, rhs)
				n *= v
			case 3:
				node = ir.NewBinaryExpr(pos, ir.OADD, node, rhs)
				n += v
			}
			node.SetType(word)
			if hi := countLimit(node); hi >= 0 && (n < 0 || n > hi) {
				t.Fatalf("step %d: result %d outside [0, %d]", i, n, hi)
			}
		}
	})
}

// Every accepted edge must imply the requested minimum. Check strict
// comparisons in both directions without overflowing at MaxInt64.
func TestCountLowerBound(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT]
	n := ir.NewNameAt(pos, types.NewPkg("ownership.countedge", "countedge").Lookup("n"), word)
	points := []int64{math.MinInt64, -2, -1, 0, 1, 2, 3, 4, 5, math.MaxInt64 - 1, math.MaxInt64}
	for _, k := range points {
		lit := ir.NewBasicLit(pos, word, constant.MakeInt64(k))
		for _, v := range points {
			for _, test := range []struct {
				op  ir.Op
				yes bool
			}{
				{ir.OEQ, v == k}, {ir.ONE, v != k}, {ir.OLT, v < k}, {ir.OLE, v <= k}, {ir.OGT, v > k}, {ir.OGE, v >= k},
			} {
				cmp := ir.NewBinaryExpr(pos, test.op, n, lit)
				for _, low := range points[3:] {
					if countLowerBound(cmp, test.yes, n, low) && v < low {
						t.Fatalf("(%d %v %d) == %t does not imply n >= %d", v, test.op, k, test.yes, low)
					}
				}
			}
		}
	}
}
