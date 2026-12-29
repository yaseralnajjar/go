// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"testing"

	"cmd/compile/internal/ir"
)

// Execute each possible last iteration with an int8 or uint8 counter,
// independently of the compiler's arithmetic on arbitrary-width constants.
func FuzzCounterProgress(f *testing.F) {
	for _, limit := range []uint8{0, 1, 126, 127, 128, 129, 254, 255} {
		for _, step := range []uint8{0, 1, 2, 3, 127, 128, 255} {
			f.Add(limit, step, true, true, true)
			f.Add(limit, step, false, false, false)
		}
	}
	f.Fuzz(func(t *testing.T, bound, stride uint8, signed, up, strict bool) {
		low, high := 0, 255
		narrow := func(v int) int { return int(uint8(v)) }
		if signed {
			low, high = -128, 127
			narrow = func(v int) int { return int(int8(v)) }
		}
		limit, step := narrow(int(bound)), narrow(int(stride))
		cmp, op := ir.OLE, ir.OADD
		if !up {
			cmp, op = ir.OGE, ir.OSUB
		}
		if strict {
			if up {
				cmp = ir.OLT
			} else {
				cmp = ir.OGT
			}
		}
		got := counterProgress(8, signed, cmp, op, constant.MakeInt64(int64(limit)), constant.MakeInt64(int64(step)))
		want := step > 0
		for i := low; i <= high && want; i++ {
			if strict && i == limit {
				continue
			}
			if up && i <= limit {
				want = narrow(i+step) > i
			}
			if !up && i >= limit {
				want = narrow(i-step) < i
			}
		}
		if got != want {
			t.Fatalf("counter %v %d, step %v %d: got %t, want %t", cmp, limit, op, step, got, want)
		}
	})
}
