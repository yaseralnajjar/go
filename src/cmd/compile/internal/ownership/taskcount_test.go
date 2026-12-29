// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"testing"

	"cmd/compile/internal/ir"
)

// Model each explicit Add as a stack of individual tickets. A Go
// issues its own tickets and consumes them immediately. Rejecting a
// request must preserve both the tickets and all past launches.
func FuzzTaskCount(f *testing.F) {
	f.Add([]byte{0, 2, 1, 3, 2, 1, 2, 1, 3, 0})
	f.Add([]byte{1, 64, 0, 1, 2, 1, 3, 0, 0, 64, 2, 64})
	f.Add([]byte{0, 1, 0, 255, 1, 254, 2, 255, 2, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		data = data[:min(len(data), 512)]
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
				want = n > 0 && n <= int64(math.MaxInt32-len(done)-len(tickets))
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

// Try all pairs of
// registration and range operands, including distinct names with the
// same upper bound. A failed transition must leave the phase intact.
func TestVariablePhase(t *testing.T) {
	x, y := new(ir.Name), new(ir.Name)
	for _, reserved := range []*ir.Name{nil, x, y} {
		for _, repeat := range []*ir.Name{x, y} {
			for _, pending := range []int64{0, 1, 2, 3} {
				for _, registered := range []bool{false, true} {

					g := taskGroup{reserved: reserved}
					g.pending = pending
					want := reserved == nil && !registered && pending == 0 || reserved == repeat && registered && pending == 2
					if got := g.start(2, registered, repeat); got != want {
						t.Fatalf("reserve %p, range %p, pending %d, registered %t: got %t", reserved, repeat, pending, registered, got)
					}
					if !want {
						if g.reserved != reserved || g.completions.limit != 0 || g.launched != 0 || g.pending != pending {
							t.Fatal("changed rejected phase")
						}
						continue
					}
					if g.start(2, true, repeat) || g.reserved != nil || g.pending != 0 || g.launched != 2 {
						t.Fatal("accepted an unmatched reservation or lost a launch")
					}
					if !g.start(1, false, nil) || !g.start(2, false, repeat) || !g.start(2, false, y) {
						t.Fatal("lost an independent launch")
					}
					c := g.completions
					if c.limit != 7 || c.fixed != 1 || c.terms[0].trips != repeat || c.terms[len(c.terms)-1].trips != y ||
						repeat == y && (len(c.terms) != 1 || c.terms[0].signals != 3) ||
						repeat != y && (len(c.terms) != 2 || c.terms[0].signals != 2 || c.terms[1].signals != 1) {
						t.Fatalf("lost exact wait operands: %+v", c)
					}
				}
			}
		}
	}
}
