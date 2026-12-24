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

// Compare both successors of two arbitrary signed comparisons with
// concrete execution. Enumerate the entire operand domain, including
// MinInt8, whose negation is still negative.
func FuzzSignedIndex(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.signedindex", "signedindex")
	typ := types.Types[types.TINT8]
	x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
	neg := ir.NewUnaryExpr(pos, ir.ONEG, x)
	neg.SetType(typ)
	ops := [...]ir.Op{ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OEQ, ir.ONE}
	for _, pair := range [][2]int8{{-127, 0}, {-128, -1}, {-1, 1}, {0, 127}, {-128, 127}} {
		f.Add(pair[0], pair[1], uint8(3), uint8(0))
	}
	f.Fuzz(func(t *testing.T, a, b int8, i, j uint8) {
		i, j = i%6, j%6
		compare := func(v, k int8, op uint8) bool {
			return [...]bool{v < k, v <= k, v > k, v >= k, v == k, v != k}[op]
		}
		entry := indexState{values: make(indexIntervals)}
		for _, left := range []bool{true, false} {
			first, ok := entry.branch(x, ops[i], int64(a), left)
			for _, right := range []bool{true, false} {
				last, reachable := first.branch(x, ops[j], int64(b), right)
				r, s := last.evaluate(x, nil), last.evaluate(neg, nil)
				for n := -128; n <= 127; n++ {
					v := int8(n)
					if compare(v, a, i) != left || compare(v, b, j) != right {
						continue
					}
					if !ok || !reachable || uint64(v) < r.lo || uint64(v) > r.hi || uint64(-v) < s.lo || uint64(-v) > s.hi {
						t.Fatalf("%d on %v %d (%t), %v %d (%t) excluded by %v or its negation %v", v, ops[i], a, left, ops[j], b, right, r, s)
					}
				}
			}
		}
	})
}

func TestSignedIndex(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("ownership.signed", "signed")
	typ := types.Types[types.TINT64]
	x := ir.NewNameAt(src.NoXPos, pkg.Lookup("x"), typ)
	neg := ir.NewUnaryExpr(src.NoXPos, ir.ONEG, x)
	neg.SetType(typ)
	empty := indexState{values: make(indexIntervals)}
	for _, test := range []struct {
		op ir.Op
		k  int64
	}{{ir.OLT, math.MinInt64}, {ir.OGT, math.MaxInt64}} {
		if _, ok := empty.branch(x, test.op, test.k, true); ok {
			t.Fatalf("impossible edge %v %d", test.op, test.k)
		}
	}
	below, _ := empty.branch(x, ir.OGE, 0, false)
	safe, _ := below.branch(x, ir.OGT, math.MinInt64, true)
	if got := safe.evaluate(neg, nil); got.lo != 1 || got.hi != math.MaxInt64 {
		t.Fatalf("negated range %v", got)
	}
	live := make(ir.NameSet)
	live.Add(x)
	stale := safe.advance(indexWrites{x: {}}, live)
	for _, state := range []indexState{empty, below, stale} {
		if got := state.evaluate(neg, nil); got.hi != math.MaxUint64 {
			t.Fatalf("possible overflow was bounded by %v", got)
		}
	}
}
