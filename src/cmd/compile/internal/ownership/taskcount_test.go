// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"internal/abi/ownershipabi"
	"math"
	"testing"
)

// Model each explicit Add as a stack of individual tickets. A Go
// issues its own tickets and consumes them immediately. Rejecting a
// request must preserve both the tickets and all past launches.
func FuzzTaskCount(f *testing.F) {
	f.Add([]byte{0, 2, 1, 3, 2, 1, 2, 1, 3, 0})
	f.Add([]byte{1, 64, 0, 1, 2, 1, 3, 0, 0, 64, 2, 64})
	f.Add([]byte{0, 1, 0, 255, 1, 254, 2, 255, 2, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		var c taskCount
		var tickets, done []int
		for len(data) >= 2 {
			op, n := data[0]%4, int64(data[1])
			data = data[2:]
			switch n {
			case 254:
				n = math.MinInt64
			case 255:
				n = math.MaxInt64
			}
			var got, want bool
			switch op {
			case 0, 1:
				if op == 0 {
					got = c.reserve(n)
				} else {
					got = c.launch(n, false)
				}
				want = n > 0 && n <= int64(ownershipabi.MaxWorkers-len(done)-len(tickets))
				if want {
					for range n {
						id := len(tickets) + len(done)
						if op == 0 {
							tickets = append(tickets, id)
						} else {
							done = append(done, id)
						}
					}
				}
			case 2:
				got = c.launch(n, true)
				want = n > 0 && n <= int64(len(tickets))
				if want {
					for range n {
						i := len(tickets) - 1
						done = append(done, tickets[i])
						tickets = tickets[:i]
					}
				}
			case 3:
				var count int64
				count, got = c.finish()
				want = len(tickets) == 0
				if want {
					if count != int64(len(done)) {
						t.Fatalf("waited for %d, want %d", count, len(done))
					}
					done = done[:0]
				}
			}
			if got != want || c.pending != int64(len(tickets)) || c.launched != int64(len(done)) {
				t.Fatalf("op %d count %d: got %v %+v, want %v with %d pending, %d launched", op, n, got, c, want, len(tickets), len(done))
			}
		}
	})
}
