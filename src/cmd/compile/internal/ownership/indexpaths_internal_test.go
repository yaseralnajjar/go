// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"testing"
)

// Enumerate both inputs and the result of clipping their common
// progression. Include translations against the unsigned upper bound.
func FuzzIndexProgressions(f *testing.F) {
	f.Add(byte(0), byte(2), byte(4), byte(2), byte(3), byte(11))
	f.Add(byte(0), byte(4), byte(8), byte(0), byte(1), byte(3))
	f.Add(byte(0), byte(0), byte(0), byte(0), byte(0), byte(0))
	f.Fuzz(func(t *testing.T, a, s, b, d, lo, hi byte) {
		for _, base := range []uint64{0, math.MaxUint64 - 255} {
			series := func(x, k byte) indexInterval {
				first, step := base+uint64(x%64), uint64(k%16)
				return indexInterval{first, first + 12*step, step}
			}
			x, y := series(a, s), series(b, d)
			joined := x.hull(y)
			if joined != y.hull(x) || joined.lo != min(x.lo, y.lo) || joined.hi != max(x.hi, y.hi) {
				t.Fatalf("invalid hull of %v and %v: %v", x, y, joined)
			}
			for _, r := range []indexInterval{x, y} {
				for i := range uint64(13) {
					v := r.lo + i*r.step
					if joined.step == 0 && joined.lo != v || joined.step != 0 && (v-joined.lo)%joined.step != 0 {
						t.Fatalf("hull %v excludes %d", joined, v)
					}
				}
			}
			l, h := base+uint64(lo), base+uint64(hi)
			var want indexInterval
			count := 0
			for v := joined.lo; ; v += joined.step {
				if l <= v && v <= h {
					if count == 0 {
						want.lo = v
					} else {
						want.step = v - want.hi
					}
					want.hi = v
					count++
				}
				if v == joined.hi {
					break
				}
			}
			if got, ok := joined.restrict(l, h); ok != (count > 0) || ok && got != want {
				t.Fatalf("%v inside [%d,%d] = %v, %t, want %v (%d elements)", joined, l, h, got, ok, want, count)
			}
		}
	})
}
