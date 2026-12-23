// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
)

// A loop can advance on different counters in different branches. Each
// counter has a finite domain. If none can go backwards and every trip
// advances at least one, the number of trips is finite. No actual sum
// is formed. In particular this argument cannot overflow a machine int.
//
// Derive the proof again from the final body before walk. Nested loops
// and recursive calls still need their own progress checks. This proof
// never removes scheduler polls or authorizes access to a borrowed value.
func RankedLoops(fn *ir.Func) map[*ir.ForStmt]bool {
	proved := make(map[*ir.ForStmt]bool)
	f := valueFlow{loops: make(map[*ir.ForStmt]loopEdges)}
	r := f.graph(fn, nil)
	if r == nil {
		return proved
	}
	v := orderedLocals(r)
	if len(v) == 0 {
		return proved
	}
	in := v.solve(r)
	changes := make(map[*flowPoint]rankChange)
	for p, s := range in {
		terms := v.updates(s, r.flow.stmt[p])
		if terms == nil {
			continue
		}
		var change rankChange
		for i, t := range terms[1:] {
			prev := orderTerm{i + 1, 0}
			change.record(2*i, s.difference(prev, t.lo))
			change.record(2*i+1, s.difference(t.hi, prev))
		}
		changes[p] = change
	}
	for loop, edges := range f.loops {
		if edges.ranked(changes) {
			proved[loop] = true
		}
	}
	return proved
}

// Two bits per tracked local, one for each direction. An unknown
// assignment invalidates both candidates, even on just one path.
type rankChange struct{ invalid, strict uint64 }

func (c *rankChange) record(bit int, d int8) {
	if d > 0 {
		c.invalid |= 1 << bit
	}
	if d < 0 {
		c.strict |= 1 << bit
	}
}

type loopEdges struct {
	head  *flowPoint
	count int
}

// Scan exactly the paths leading back to this header. A break or return
// carries no obligation. In the second pass cut paths at a strict step
// of any surviving counter. Reaching the header then witnesses a trip
// on which no counter is guaranteed to advance.
func (e loopEdges) ranked(changes map[*flowPoint]rankChange) bool {
	if e.count == 0 {
		return false
	}
	seen := make(map[*flowPoint]bool)
	var invalid uint64
	for pass := range 2 {
		clear(seen)
		work := slices.Clone(e.head.pred[:e.count])
		for len(work) > 0 {
			p := work[len(work)-1]
			work = work[:len(work)-1]
			if p == e.head {
				if pass == 1 {
					return false
				}
				continue
			}
			if seen[p] {
				continue
			}
			seen[p] = true
			c := changes[p]
			if pass == 0 {
				invalid |= c.invalid
			} else if c.strict&^invalid != 0 {
				continue
			}
			work = append(work, p.pred...)
		}
	}
	return true
}
