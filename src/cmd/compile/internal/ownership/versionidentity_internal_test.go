// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"math/big"
	"testing"

	"cmd/compile/internal/ir"
)

// Compare the compiler's checked int arithmetic with an unbounded product.
// Enumerate small iteration spaces independently, in execution order. Every
// tuple must produce the next ordinal with no holes, collisions or overlap
// with the previously reserved interval.
func FuzzVersionOrdinals(f *testing.F) {
	f.Add(int64(0), int64(2), int64(3), int64(4))
	f.Add(int64(8), int64(1), int64(1), int64(1))
	f.Add(int64(math.MaxInt64-6), int64(2), int64(1), int64(3))
	f.Add(int64(math.MaxInt64-5), int64(2), int64(1), int64(3))
	f.Add(int64(0), int64(1<<32), int64(1<<32), int64(1))
	f.Add(int64(0), int64(1), int64(math.MaxInt64), int64(1))
	f.Fuzz(func(t *testing.T, used, a, b, c int64) {
		if used < 0 || a < 1 || b < 1 || c < 1 {
			return
		}
		fn := new(ir.Func)
		loops := make([]versionLoop, 3)
		size := big.NewInt(1)
		for i, limit := range []int64{a, b, c} {
			loops[i] = versionLoop{key: &ir.Name{Curfn: fn}, limit: limit}
			size.Mul(size, big.NewInt(limit))
		}
		end := new(big.Int).Add(size, big.NewInt(used))
		idx, ok := versionOrdinal(fn, loops, used)
		if ok != end.IsInt64() {
			t.Fatalf("reserved %v for end %v", ok, end)
		}
		if !ok {
			return
		}
		if idx.repeat != size.Int64() || idx.base != used+1 {
			t.Fatalf("wrong interval %d + %d, want %d + %v", idx.base, idx.repeat, used+1, size)
		}
		if idx.repeat > 4096 {
			return
		}
		keys := make(map[*ir.Name]int64)
		want := used
		for i := range a {
			keys[loops[0].key] = i
			for j := range b {
				keys[loops[1].key] = j
				for k := range c {
					keys[loops[2].key] = k
					got := idx.base
					for _, step := range idx.steps {
						got += keys[step.key] * step.stride
					}
					want++
					if got != want {
						t.Fatalf("ordinal(%d,%d,%d) = %d, want %d", i, j, k, got, want)
					}
				}
			}
		}
	})
}
