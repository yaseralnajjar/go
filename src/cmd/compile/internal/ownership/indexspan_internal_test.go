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

// Compare interval arithmetic with actual Go evaluation, including
// negative results, truncated conversions and wrap in the source type.
// The high endpoints can be anywhere in the type's domain. Sample
// both ends and an interior point of each input interval.
func FuzzIndexArithmetic(f *testing.F) {
	initReleaseTestTypes()
	for _, n := range []uint64{0, 1, 2, 3, 7, 8, 63, 64, 127, 128, 254, 255, math.MaxInt64, math.MaxUint64} {
		f.Add(n, n, uint64(0), uint64(1))
		f.Add(n, n+1, n-1, n)
		f.Add(uint64(0), n, uint64(1), n+1)
	}
	pkg := types.NewPkg("index.arithmetic", "arithmetic")
	f.Fuzz(func(t *testing.T, a, b, c, d uint64) {
		checkIndexArithmetic[int8](t, pkg, types.TINT8, a, b, c, d)
		checkIndexArithmetic[uint8](t, pkg, types.TUINT8, a, b, c, d)
		checkIndexArithmetic[int64](t, pkg, types.TINT64, a, b, c, d)
		checkIndexArithmetic[uint64](t, pkg, types.TUINT64, a, b, c, d)
	})
}

func checkIndexArithmetic[T int8 | uint8 | int64 | uint64](t *testing.T, pkg *types.Pkg, kind types.Kind, a, b, c, d uint64) {
	pos := src.NoXPos
	typ := types.Types[kind]
	x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), typ)
	facts := make(indexIntervals)
	inputs := func(name *ir.Name, lo, hi T) [3]T {
		lo, hi = min(lo, hi), max(lo, hi)
		mid := lo + T((uint64(hi)-uint64(lo))/2)
		if lo >= 0 {
			r := interval(uint64(lo), uint64(hi))
			// Exercise sparse inputs as well as dense ones. Round
			// the last input down to the last reachable value.
			if r.lo < r.hi {
				r.step = 1 + (r.lo^r.hi)%(r.hi-r.lo)
				r.hi -= (r.hi - r.lo) % r.step
				hi = T(r.hi)
				mid = T(r.lo + (r.hi-r.lo)/r.step/2*r.step)
			}
			facts.set(name, r)
		}
		return [3]T{lo, mid, hi}
	}
	left, right := inputs(x, T(a), T(b)), inputs(y, T(c), T(d))
	for _, op := range []ir.Op{ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH, ir.OAND} {
		var rhs ir.Node = y
		if op == ir.OLSH || op == ir.ORSH {
			rhs = ir.NewInt(pos, int64(c&127))
		}
		expr := ir.NewBinaryExpr(pos, op, x, rhs)
		expr.SetType(typ)
		r := facts.interval(expr)
		for _, m := range left {
			for _, n := range right {
				var v T
				switch op {
				case ir.OADD:
					v = m + n
				case ir.OSUB:
					v = m - n
				case ir.OMUL:
					v = m * n
				case ir.ODIV:
					if n == 0 {
						continue
					}
					v = m / n
				case ir.OMOD:
					if n == 0 {
						continue
					}
					v = m % n
				case ir.OLSH:
					v = m << (c & 127)
				case ir.ORSH:
					v = m >> (c & 127)
				case ir.OAND:
					v = m & n
				}
				if !containsIndex(r, uint64(v)) {
					t.Fatalf("%v %v on %v and %v yields %d outside %+v", typ, op, left, right, v, r)
				}
			}
		}
	}
	for _, to := range []types.Kind{types.TINT8, types.TUINT8, types.TINT64, types.TUINT64} {
		conv := ir.NewConvExpr(pos, ir.OCONV, types.Types[to], x)
		r := facts.interval(conv)
		for _, m := range left {
			var got uint64
			switch to {
			case types.TINT8:
				got = uint64(int8(m))
			case types.TUINT8:
				got = uint64(uint8(m))
			case types.TINT64:
				got = uint64(int64(m))
			case types.TUINT64:
				got = uint64(m)
			}
			if !containsIndex(r, got) {
				t.Fatalf("%v to %v on %v yields %d outside %+v", typ, to, left, got, r)
			}
		}
	}
}

// An untyped integer has no machine size. In particular -1 must not
// become a small positive bound by assuming a width for its literal.
func TestIndexLiteralBounds(t *testing.T) {
	initReleaseTestTypes()
	for _, v := range []int64{-1, math.MinInt64, 0, math.MaxInt64} {
		lo, hi := indexSpan(ir.NewInt(src.NoXPos, v))
		if v < 0 && (lo != 0 || hi != math.MaxUint64) || v >= 0 && (lo != uint64(v) || hi != uint64(v)) {
			t.Fatalf("literal %d: unexpected interval [%d,%d]", v, lo, hi)
		}
	}
}

func containsIndex(r indexInterval, v uint64) bool {
	if r.lo == r.hi {
		return r.step == 0 && v == r.lo
	}
	return r.step > 0 && r.lo <= v && v <= r.hi && (r.hi-r.lo)%r.step == 0 && (v-r.lo)%r.step == 0
}
