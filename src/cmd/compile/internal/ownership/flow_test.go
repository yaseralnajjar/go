// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/internal/src"
	"testing"
)

// Compare the backwards worklist with the defining property of live-out:
// some forward path reaches a use before crossing a definition. Include
// loops, disconnected code, joins and simultaneous uses and definitions.
func FuzzFlowLiveness(f *testing.F) {
	f.Add([]byte{1, 2, 0, 0, 1, 0, 1, 0, 1})
	f.Add([]byte{0, 0, 0x11})
	f.Add([]byte{1, 3, 0, 2, 3, 0x12, 1, 1, 0x21, 0, 0, 0x0f})
	f.Fuzz(func(t *testing.T, data []byte) {
		const maxPoints = 64
		n := min(len(data)/3, maxPoints)
		if n == 0 {
			return
		}
		names := [...]*ir.Name{new(ir.Name), new(ir.Name), new(ir.Name), new(ir.Name)}
		g := flowGraph{uses: make(map[*ir.Name][]*flowPoint)}
		points := make([]flowPoint, n)
		for i := range points {
			p := &points[i]
			for _, dst := range data[3*i : 3*i+2] {
				if int(dst) < n {
					g.edge(p, &points[dst])
				}
			}
			flags := data[3*i+2]
			for j, x := range names {
				if flags&(1<<j) != 0 {
					g.uses[x] = append(g.uses[x], p)
				}
				if int(flags>>4) == j+1 {
					p.def = x
				}
			}
		}
		for j, x := range names {
			got := make(map[*flowPoint]bool)
			g.liveOut(x, func(p *flowPoint) {
				if got[p] {
					t.Fatal("repeated live point")
				}
				got[p] = true
			})
			for i := range points {
				var seen uint64
				var reaches func(byte) bool
				reaches = func(k byte) bool {
					if int(k) >= n || seen&(1<<k) != 0 {
						return false
					}
					seen |= 1 << k
					flags := data[3*k+2]
					if flags&(1<<j) != 0 {
						return true
					}
					return int(flags>>4) != j+1 && (reaches(data[3*k]) || reaches(data[3*k+1]))
				}
				want := reaches(data[3*i]) || reaches(data[3*i+1])
				if got[&points[i]] != want {
					t.Fatalf("live-out at %d for name %d = %t, want %t", i, j, !want, want)
				}
			}
		}
	})
}

// Starting at every possible append, follow the backing buffer forward.
// A later view can carry that buffer, and the next growth can invalidate
// it. The backward checker must reject every path to such a stale read.
// Disconnected or ill-scoped generated paths can cause extra rejections.
func FuzzFlowGrowth(f *testing.F) {
	f.Add([]byte{1, 9, 1, 2, 9, 2, 3, 9, 1, 9, 9, 3})
	f.Add([]byte{1, 9, 2, 2, 9, 1, 0, 9, 3})
	f.Add([]byte{1, 9, 6, 2, 9, 1, 9, 9, 3})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data)/3, 64)
		if n < 2 {
			return
		}
		owner, dst := new(ir.Name), new(ir.Name)
		// A factory or clone can own a dynamic allocation from birth.
		factory := data[2]&4 != 0
		if factory {
			owner.Defn = ir.NewAssignStmt(src.NoXPos, owner, ir.NewCallExpr(src.NoXPos, ir.OCALLFUNC, nil, nil))
		}
		points := make([]flowPoint, n)
		g := flowGraph{uses: map[*ir.Name][]*flowPoint{}}
		const (
			reset = iota
			grow
			bind
			use
		)
		binding := -1
		for i := range points {
			p := &points[i]
			for _, j := range data[3*i : 3*i+2] {
				if int(j) < n {
					g.edge(p, &points[j])
				}
			}
			switch data[3*i+2] & 3 {
			case reset:
				p.def = owner
			case grow:
				p.grow = owner
			case bind:
				if binding >= 0 {
					return
				}
				binding = i
				p.def = dst
			case use:
				g.uses[dst] = append(g.uses[dst], p)
			}
		}
		if binding < 0 || g.invalidatesView(dst, owner) {
			return
		}
		type state struct {
			at                         int
			dynamic, borrowed, invalid bool
		}
		var queue []state
		for i := range points {
			queue = append(queue, state{at: i, dynamic: factory})
		}
		seen := map[state]bool{}
		for len(queue) > 0 {
			s := queue[0]
			queue = queue[1:]
			if seen[s] {
				continue
			}
			seen[s] = true
			i := s.at
			switch data[3*i+2] & 3 {
			case reset:
				s.dynamic, s.borrowed, s.invalid = factory, false, false
			case grow:
				s.dynamic = true
				s.invalid = s.invalid || s.borrowed
			case bind:
				s.borrowed, s.invalid = s.dynamic, false
			case use:
				if s.invalid {
					t.Fatalf("accepted use %d after growth of view bound at %d", i, binding)
				}
			}
			for _, j := range data[3*i : 3*i+2] {
				if int(j) < n {
					s.at = int(j)
					queue = append(queue, s)
				}
			}
		}
	})
}
