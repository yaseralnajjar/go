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

// Check interval coverage and compare the inferred truth value with
// direct evaluation at every point where any operand can change.
func FuzzIntegerPartitions(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.partitions", "partitions")
	x := ir.NewNameAt(pos, pkg.Lookup("x"), types.Types[types.TINT64])
	for _, k := range []int64{math.MinInt64, math.MinInt64 + 1, -1, 0, 1, math.MaxInt64 - 1, math.MaxInt64} {
		f.Add(k, k, k)
		f.Add(k-1, k, k+1)
		f.Add(k, -k, int64(0))
	}
	f.Fuzz(func(t *testing.T, a, b, c int64) {
		// (a <= x && x < b) || x == c. A short-circuited comparison
		// need not partition the domain when its outcome is irrelevant.
		lower := ir.NewBinaryExpr(pos, ir.OLE, ir.NewInt(pos, a), x)
		upper := ir.NewBinaryExpr(pos, ir.OLT, x, ir.NewInt(pos, b))
		equal := ir.NewBinaryExpr(pos, ir.OEQ, ir.NewInt(pos, c), x)
		both := ir.NewLogicalExpr(pos, ir.OANDAND, lower, upper)
		cond := ir.NewLogicalExpr(pos, ir.OOROR, both, equal)
		next := int64(math.MinInt64)
		complete := false
		ok := allPartitions(func(p *intPartition) bool {
			v, ok := p.test(cond, x)
			if !ok || p.lo != next || p.hi < p.lo || complete {
				t.Fatalf("invalid interval %+v after %d", p, next)
			}
			for _, i := range []int64{p.lo, p.hi, a - 1, a, a + 1, b - 1, b, b + 1, c - 1, c, c + 1} {
				if p.lo <= i && i <= p.hi && v != (a <= i && i < b || i == c) {
					t.Fatalf("wrong result %t at %d in %+v", v, i, p)
				}
			}
			complete = p.hi == math.MaxInt64
			next = p.hi + 1
			return true
		})
		if !ok || !complete {
			t.Fatal("partition left an uncovered interval")
		}
	})
}
