// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// The counter in the first word of each retired array records the
// iteration that filled it. Only the final generation can have spare
// capacity at release. Reusing storage in place would revoke a live view.
func TestLoopViewLedger(t *testing.T) {
	const n = 1 << 16
	benchmarkLedger(t, "loopview", func(pipe io.Reader) error {
		var retired uint64
		var capacity int
		stats, err := readLedger(pipe, "ok\n", func(g generation, counter uint64) {
			retired++
			if retired == 1 {
				// Optimized code starts in the frame buffer. With -N
				// the first append allocates a single element.
				capacity = 1
				if g.size == 64 {
					capacity = 8
				}
			}
			// Reproduce the visible capacities with ordinary Go. The
			// allocator reserves an eight-page span for intermediate
			// arrays while exposing only the requested capacity.
			size := uint64(capacity) * 8
			if size > 8192 && size < 65536 {
				size = 65536
			}
			want := uint64(min(n, capacity-1))
			if !t.Failed() && (g.id != retired || g.size != size || counter != want) {
				t.Errorf("release %d: got %+v at %d, want %d bytes at %d", retired, g, counter, size, want)
			}
			if capacity > n {
				capacity = 0
			} else {
				capacity = cap(append(make([]int, capacity), 0))
			}
		})
		if err != nil || capacity != 0 || stats.acquired != retired || stats.resizes != 0 || stats.peakObjects != 2 {
			return fmt.Errorf("ledger %+v, retired %d, next capacity %d: %v", stats, retired, capacity, err)
		}
		return nil
	})
}
