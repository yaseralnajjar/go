// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"math/rand/v2"
	"runtime"
	"testing"
)

func checkTimerOrder(t *testing.T, deadlines []uint64) {
	t.Helper()
	var order [65]uint32
	if !runtime.OwnershipTimerOrder(deadlines, order[:len(deadlines)]) {
		t.Fatalf("inconsistent heap for %v", deadlines)
	}
	var seen [65]bool
	var last uint64
	for _, id := range order[:len(deadlines)] {
		i := id - 1
		if seen[i] || deadlines[i] < last {
			t.Fatalf("deadlines %v: got %v", deadlines, order[:len(deadlines)])
		}
		seen[i], last = true, deadlines[i]
	}
}

func TestOwnershipTimerOrder(t *testing.T) {
	r := rand.New(rand.NewPCG(13, 17))
	for n := 0; n <= 65; n++ {
		d := make([]uint64, n)
		for _, f := range []func(int) uint64{
			func(i int) uint64 { return 1 },
			func(i int) uint64 { return uint64(i + 1) },
			func(i int) uint64 { return ^uint64(i) },
			func(i int) uint64 { return 1<<63 + uint64(i%7) - 3 },
		} {
			for i := range d {
				d[i] = f(i)
			}
			checkTimerOrder(t, d)
		}
		for range 64 {
			for i := range d {
				d[i] = 1 | r.Uint64()
			}
			checkTimerOrder(t, d)
		}
	}
}

func FuzzOwnershipTimerOrder(f *testing.F) {
	f.Add([]byte{9, 8, 6, 6, 6, 5, 4, 2, 1})
	f.Fuzz(func(t *testing.T, b []byte) {
		var d [65]uint64
		n := min(len(b), len(d))
		for i, v := range b[:n] {
			d[i] = uint64(v) + 1
		}
		checkTimerOrder(t, d[:n])
	})
}
