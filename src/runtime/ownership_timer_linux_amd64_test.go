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

func checkTimerOrder(t *testing.T, deadlines []uint64, withdraw ...uint32) {
	t.Helper()
	var order [65]uint32
	if !runtime.OwnershipTimerOrder(deadlines, order[:len(deadlines)], withdraw) {
		t.Fatalf("inconsistent heap for %v", deadlines)
	}
	var seen [65]bool
	var last uint64
	for pos, id := range order[:len(deadlines)] {
		i := id - 1
		if seen[i] || pos < len(withdraw) && id != withdraw[pos] || pos >= len(withdraw) && deadlines[i] < last {
			t.Fatalf("deadlines %v, withdrawals %v: got %v", deadlines, withdraw, order[:len(deadlines)])
		}
		seen[i] = true
		if pos >= len(withdraw) {
			last = deadlines[i]
		}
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
			// Match arbitrary channel peers, then expire all remaining
			// timers. The survivors must still form a min-heap.
			ids := make([]uint32, n)
			for i, v := range r.Perm(n) {
				ids[i] = uint32(v + 1)
			}
			checkTimerOrder(t, d, ids[:r.IntN(n+1)]...)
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
		// Use a second view of the input to choose unique withdrawal
		// IDs. Each step swaps one ID out of the remaining suffix.
		if n == 0 {
			return
		}
		var ids [65]uint32
		for i := range n {
			ids[i] = uint32(i + 1)
		}
		count := int(b[0]) % (n + 1)
		for i := range count {
			j := i + int(b[n-1-i])%(n-i)
			ids[i], ids[j] = ids[j], ids[i]
		}
		checkTimerOrder(t, d[:n], ids[:count]...)
	})
}
