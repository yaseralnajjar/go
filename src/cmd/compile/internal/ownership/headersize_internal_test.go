// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Follow concrete lengths through both outcomes of the comparison.
// Check the branch, the join with a sibling path and a loop widening.
// Use ordinary Go comparisons as an oracle, including reversed operands.
func FuzzHeaderSize(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("header.size", "size")
	sig := types.NewSignature(nil, []*types.Field{types.NewField(pos, pkg.Lookup("s"), types.Types[types.TSTRING])}, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("use"), sig)
	fn.DeclareParams(true)
	x := fn.Dcl[0]
	r := &reachingValues{fn: fn}
	length := ir.NewUnaryExpr(pos, ir.OLEN, x)
	length.SetType(types.Types[types.TINT])
	for i := range 12 {
		f.Add(uint8(i), int64(0), int64(1), int64(0))
		f.Add(uint8(i), int64(1), int64(1), int64(1))
		f.Add(uint8(i), int64(maxOwnedBytes), int64(0), int64(math.MaxInt64))
	}
	f.Fuzz(func(t *testing.T, op uint8, a, b, k int64) {
		if a < 0 || b < 0 || a > maxOwnedBytes || b > maxOwnedBytes || k < 0 {
			return
		}
		v := ir.NewInt(pos, k)
		v.SetType(types.Types[types.TINT])
		ops := [...]ir.Op{ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OEQ, ir.ONE}
		i := op % 6
		test := ir.NewBinaryExpr(pos, ops[i], length, v)
		left, right := a, k
		if op%12 >= 6 {
			test.X, test.Y = test.Y, test.X
			left, right = right, left
		}
		yes := [...]bool{left < right, left <= right, left > right, left >= right, left == right, left != right}[i]
		start := sizeInterval{min(a, b), max(a, b)}
		in := headerSizes{x: start}
		got := r.sizeBranch(in, test, yes)
		narrow := got[x]
		if narrow.low > a || narrow.high < a || in[x] != start {
			t.Fatalf("lost %d in %v %v %v = %t, got %+v", a, left, ops[i], right, yes, narrow)
		}
		got.join(headerSizes{x: exactSize(b)}, op&16 != 0)
		if interval := got[x]; interval.low > start.low || interval.high < start.high {
			t.Fatalf("join lost %+v in %+v", start, interval)
		}
		checkSizeEndpoints(t, ir.OADD, start, exactSize(k), start.plus(exactSize(k)))
	})
}
