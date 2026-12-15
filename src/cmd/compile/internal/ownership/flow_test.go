// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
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

// Compare all graph paths with straight-line execution from each
// possible case. Only an explicit fallthrough executes another body.
func FuzzSwitchFlow(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("switch.flow", "flow")
	x := ir.NewNameAt(pos, pkg.Lookup("x"), types.Types[types.TINT])
	f.Add([]byte{1, 1, 2, 3}, uint8(1))
	f.Add([]byte{0, 1, 3, 1, 0}, uint8(5))
	f.Add([]byte{1, 1, 1, 1, 1}, uint8(0))
	f.Fuzz(func(t *testing.T, steps []byte, def uint8) {
		if len(steps) == 0 || len(steps) > 24 {
			return
		}
		d := int(def) % (len(steps) + 1)
		cases := make([]*ir.CaseClause, len(steps))
		for i, step := range steps {
			k := ir.NewInt(pos, int64(i))
			body := ir.Nodes{ir.NewAssignStmt(pos, x, k)}
			switch step & 3 {
			case 1:
				if i+1 < len(steps) {
					body.Append(ir.NewBranchStmt(pos, ir.OFALL, nil))
				}
			case 2:
				body.Append(ir.NewBranchStmt(pos, ir.OBREAK, nil))
			case 3:
				body.Append(ir.NewReturnStmt(pos, nil))
			}
			list := ir.Nodes{k}
			if i == d {
				list = nil
			}
			cases[i] = ir.NewCaseStmt(pos, list, body)
		}
		g := newForwardGraph()
		exit := new(flowPoint)
		entry := g.stmt(ir.NewSwitchStmt(pos, x, cases), exit, flowTargets{})
		next := g.forward.next
		stmt := g.forward.stmt
		edges := next[entry]
		want := len(steps)
		if d == len(steps) {
			want++
		}
		if !g.valid || len(edges) != want {
			t.Fatalf("%x default %d: %d dispatch edges, want %d", steps, d, len(edges), want)
		}
		starts := make(map[ir.Node]*flowPoint)
		for _, p := range edges {
			starts[stmt[p]] = p
		}
		if len(starts) != want || (starts[nil] == exit) != (d == len(steps)) {
			t.Fatal("incorrect direct dispatch")
		}
		for i, cc := range cases {
			p := starts[cc.Body[0]]
			for j := i; ; j++ {
				if p == nil || stmt[p] != cases[j].Body[0] || len(next[p]) != 1 {
					t.Fatalf("%x from %d: missing case %d", steps, i, j)
				}
				p = next[p][0]
				switch steps[j] & 3 {
				case 1:
					if j+1 < len(steps) {
						continue
					}
				case 2:
					if stmt[p] != cases[j].Body[1] || len(next[p]) != 1 {
						t.Fatal("missing break")
					}
					p = next[p][0]
				case 3:
					if stmt[p] != cases[j].Body[1] || len(next[p]) != 0 {
						t.Fatal("return reaches a successor")
					}
					p = nil
				}
				if p != nil && p != exit {
					t.Fatal("missing switch exit")
				}
				break
			}
		}
	})
}

// Compare the forward verifier to a transitive-closure oracle. Erase
// each edge incident to the binding. A path from entry or a mutation
// to a projection in the remaining graph means the loan is stale.
func FuzzEntryLifetime(f *testing.F) {
	f.Add([]byte{1, 2, 4, 2, 3, 1, 1, 3, 2}, uint8(0))
	f.Add([]byte{1, 1, 0, 2, 2, 2, 1, 3, 1}, uint8(0))
	f.Add([]byte{1, 1, 0, 2, 2, 4, 1, 3, 1}, uint8(0))
	f.Add([]byte{1, 1, 0, 2, 2, 3}, uint8(0))
	f.Fuzz(func(t *testing.T, data []byte, binding uint8) {
		n := min(len(data)/3, 32)
		if n == 0 {
			return
		}
		def := int(binding) % n
		b := entryBinding{value: new(ir.Name), table: new(ir.Name)}
		g := newForwardGraph()
		g.uses[b.value] = nil
		g.uses[b.table] = nil
		points := make([]flowPoint, n)
		reach := make([]uint32, n)
		var uses, invalid uint32
		for i := range n {
			p := &points[i]
			for _, dst := range data[3*i : 3*i+2] {
				j := int(dst)
				if j < n {
					g.edge(p, &points[j])
					if i != def && j != def {
						reach[i] |= 1 << j
					}
				}
			}
			if i == def {
				continue
			}
			reach[i] |= 1 << i
			flags := data[3*i+2]
			if flags&1 != 0 {
				uses |= 1 << i
				g.access(p, flowAccess{loan: loan{root: b.value}})
			}
			if flags&2 != 0 || i == 0 {
				invalid |= 1 << i
			}
			for _, mask := range []byte{2, 4} {
				if flags&mask != 0 {
					g.access(p, flowAccess{loan: loan{root: b.table}, read: mask == 4})
				}
			}
		}
		for j := range n {
			for i := range n {
				if reach[i]&(1<<j) != 0 {
					reach[i] |= reach[j]
				}
			}
		}
		want := true
		for i, set := range reach {
			if invalid&(1<<i) != 0 && set&uses != 0 {
				want = false
			}
		}
		if got := g.validEntry(b, &points[0], &points[def]); got != want {
			t.Fatalf("graph %x with binding at %d: valid %v, want %v", data[:3*n], def, got, want)
		}
	})
}
