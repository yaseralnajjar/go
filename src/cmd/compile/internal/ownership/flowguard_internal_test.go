// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
)

// Compare the two dataflow walks with concrete interpretation under
// every assignment to three invariant booleans. Each instruction can
// branch, including to a prior binding. A repeated machine state ends a
// deterministic trace. Either analysis can conservatively lose facts at
// a join, but neither can approve a trace with an invalid access.
func FuzzGuardedLoans(f *testing.F) {
	f.Add([]byte{1, 0, 2, 2, 0, 2, 3, 0, 4, 4, 1, 5, 5, 0, 6})
	f.Add([]byte{0, 1, 2, 1, 1, 2, 5, 0, 0})
	f.Add([]byte{1, 0, 2, 3, 1, 2, 5, 0, 0})
	f.Add([]byte{2, 0, 1, 4, 1, 2, 5, 0, 2})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data)/3, 48)
		if n == 0 {
			return
		}
		var keys [3]guardSpan
		x, a, b := new(ir.Name), new(ir.Name), new(ir.Name)
		places := [...]loan{{root: a, hi: 1}, {root: b, hi: 1}}
		plan := joinedLoan{decl: new(ir.AssignStmt), sources: make(map[*ir.AssignStmt]loan)}
		g := newForwardGraph()
		g.uses[x], g.uses[a], g.uses[b] = nil, nil, nil
		f := g.forward
		f.guards = make(map[*flowPoint]flowGuard)
		points := make([]flowPoint, n+1)
		for i := range n {
			p := &points[i]
			g.edge(p, &points[i+1])
			other := int(data[3*i+2]) % (n + 1)
			if other != i+1 {
				g.edge(p, &points[other])
				k := int(data[3*i+1]) % len(keys)
				f.guards[p] = flowGuard{test: &keys[k], arm: i + 1, yes: &points[i+1]}
			}
			switch op := data[3*i] % 6; op {
			case 1, 2:
				as := new(ir.AssignStmt)
				plan.sources[as] = places[op-1]
				f.stmt[p] = as
			case 3, 4:
				g.access(p, flowAccess{loan: places[op-3]})
			case 5:
				g.access(p, flowAccess{loan: loan{root: x, hi: 1}})
			}
		}
		entry := &points[0]
		f.orderGuards(entry)
		forward := plan.safe(f, entry, x, nil)
		backward := plan.verify(g, entry, x, places[0], nil) && plan.verify(g, entry, x, places[1], nil)
		for bits := range 1 << len(keys) {
			var seen [48][3]bool
			var owner byte
			for pc := 0; pc < n && !seen[pc][owner]; {
				seen[pc][owner] = true
				ins := data[3*pc:]
				switch op := ins[0] % 6; op {
				case 1, 2:
					owner = op
				case 3, 4:
					if owner == op-2 {
						owner = 0
					}
				case 5:
					if owner == 0 && (forward || backward) {
						t.Fatalf("invalid use at %d, guards %03b: forward=%t backward=%t graph=%x", pc, bits, forward, backward, data[:3*n])
					}
				}
				if bits&(1<<(int(ins[1])%len(keys))) != 0 {
					pc++
				} else {
					pc = int(ins[2]) % (n + 1)
				}
			}
		}
	})
}

// Independent decisions must not retain the history of an entire
// function in either the forward or the reverse walk.
func TestGuardLifetime(t *testing.T) {
	var points [257]flowPoint
	g := newForwardGraph()
	flow := g.forward
	flow.guards = make(map[*flowPoint]flowGuard)
	for i := 0; i < len(points)-1; i += 2 {
		span := new(guardSpan)
		for j := i; j <= i+1; j++ {
			p, next := &points[j], &points[j+1]
			g.edge(p, next)
			flow.guards[p] = flowGuard{test: span, arm: j + 1, yes: next}
		}
	}
	flow.orderGuards(&points[0])
	for _, reverse := range []bool{false, true} {
		var facts pathFacts
		for i := range len(points) - 1 {
			j := i
			if reverse {
				j = len(points) - 2 - i
			}
			p := &points[j]
			var ok bool
			facts, ok = facts.edge(flow, p, &points[j+1])
			if !ok || len(facts.known) != 1 || !facts.known[flow.guards[p].test] {
				t.Fatalf("at %d, reverse=%t: %v", j, reverse, facts)
			}
		}
	}
}
