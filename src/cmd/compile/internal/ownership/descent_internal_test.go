// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"testing"

	"cmd/compile/internal/ir"
)

// Enumerate the inputs reaching a recursive edge. Use mathematical
// integers for the result so wrapping subtraction cannot pass as progress.
func TestRecursionByteDomain(t *testing.T) {
	for _, signed := range []bool{false, true} {
		min, max := 0, 255
		if signed {
			min, max = -128, 127
		}
		for _, guard := range []ir.Op{ir.OLT, ir.OLE, ir.OEQ} {
			for k := 0; k <= max; k++ {
				floor := recursionFloor(guard, signed, uint64(k))
				for n := min; n <= max; n++ {
					if guard == ir.OLT && n < k || guard == ir.OLE && n <= k || guard == ir.OEQ && n == k {
						continue
					}
					if floor != 0 && n < int(floor) {
						t.Fatalf("guard n %v %d admits %d below %d", guard, k, n, floor)
					}
				}
			}
		}
	}
	for _, op := range []ir.Op{ir.OSUB, ir.ODIV, ir.ORSH} {
		for step := 0; step <= 255; step++ {
			// Scan downwards. Once an input fails, every proof covering
			// that input must also fail.
			safe := true
			for n := 255; n >= 0; n-- {
				next := n
				switch op {
				case ir.OSUB:
					next = n - step
				case ir.ODIV:
					if step != 0 {
						next = n / step
					}
				case ir.ORSH:
					next = n >> step
				}
				safe = safe && next >= 0 && next < n
				if decreasingStep(op, uint64(n), uint64(step)) != safe {
					t.Fatalf("n %v %d for n >= %d: want safe=%v", op, step, n, safe)
				}
			}
		}
	}
}

func FuzzRecursionDescent(f *testing.F) {
	for _, k := range []uint64{0, 1, 2, 63, 64, math.MaxInt64, math.MaxUint64 - 1, math.MaxUint64} {
		f.Add(k, k, k)
		f.Add(k, k+1, k+1)
		f.Add(k, k+1, uint64(1))
	}
	f.Fuzz(func(t *testing.T, k, n, step uint64) {
		for _, guard := range []ir.Op{ir.OLT, ir.OLE, ir.OEQ, ir.OGT} {
			least := recursionFloor(guard, false, k)
			if least == 0 {
				continue
			}
			if guard == ir.OLT && n < k || guard == ir.OLE && n <= k || guard == ir.OEQ && n == k {
				continue
			}
			if n < least {
				t.Fatalf("guard n %v %d admits %d below %d", guard, k, n, least)
			}
			for _, op := range []ir.Op{ir.OSUB, ir.ODIV, ir.ORSH, ir.OADD} {
				if !decreasingStep(op, least, step) {
					continue
				}
				var next uint64
				switch op {
				case ir.OSUB:
					next = n - step
				case ir.ODIV:
					next = n / step
				case ir.ORSH:
					next = n >> step
				default:
					t.Fatalf("accepted %v", op)
				}
				if next >= n {
					t.Fatalf("guard n %v %d admits %d %v %d = %d", guard, k, n, op, step, next)
				}
			}
		}
	})
}
