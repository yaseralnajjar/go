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
	if len(v.locals) == 0 {
		return proved
	}
	in := v.solve(r)
	changes := make(map[*flowPoint]rankChange)
	for p, s := range in {
		changes[p] = v.change(s, r.flow.stmt[p])
	}
	for loop, edges := range f.loops {
		if edges.count > 0 && rankedPaths(edges.head.pred[:edges.count], func(p *flowPoint) bool { return p == edges.head }, func(p *flowPoint) []*flowPoint { return p.pred }, changes) {
			proved[loop] = true
		}
	}
	if len(proved) < len(f.loops) {
		refineRanks(fn, proved)
	}
	return proved
}

func (v orderVars) change(s orderState, stmt ir.Node) rankChange {
	terms := v.updates(s, stmt)
	if terms == nil {
		return rankChange{}
	}
	var change rankChange
	for i, t := range terms[1 : 1+len(v.locals)] {
		prev := orderTerm{i + 1, 0}
		change.record(2*i, s.difference(prev, t.lo))
		change.record(2*i+1, s.difference(t.hi, prev))
	}
	return change
}

// Rebuild the control flow from the final function, without relying
// on a bounds annotation or a prior pass. A scan can skip its inner
// loop only on a path excluded by an earlier test. Joining all visits
// to the inner header would incorrectly admit a trip with no progress.
func refineRanks(fn *ir.Func, proved map[*ir.ForStmt]bool) {
	var a cursorAnalysis
	loops := make(map[*ir.ForStmt]loopEdges)
	r := a.graph(fn, nil, loops)
	if r == nil {
		return
	}
	pred := make(map[zonePoint][]zonePoint)
	vars, states := a.zones(r, pred)
	if states == nil {
		return
	}
	changes := make(map[zonePoint]rankChange)
	for p, zones := range states {
		for i, z := range zones {
			changes[zonePoint{p, i}] = vars.change(z.orderState, r.flow.stmt[p])
		}
	}
	for loop, e := range loops {
		if proved[loop] || e.count == 0 {
			continue
		}
		var back []zonePoint
		for i := range states[e.head] {
			for _, from := range pred[zonePoint{e.head, i}] {
				if slices.Contains(e.head.pred[:e.count], from.at) {
					back = append(back, from)
				}
			}
		}
		if rankedPaths(back, func(p zonePoint) bool { return p.at == e.head }, func(p zonePoint) []zonePoint { return pred[p] }, changes) {
			proved[loop] = true
		}
	}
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
func rankedPaths[P comparable](back []P, head func(P) bool, pred func(P) []P, changes map[P]rankChange) bool {
	seen := make(map[P]bool)
	var invalid uint64
	for pass := range 2 {
		clear(seen)
		work := slices.Clone(back)
		for len(work) > 0 {
			p := work[len(work)-1]
			work = work[:len(work)-1]
			if head(p) {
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
			work = append(work, pred(p)...)
		}
	}
	return true
}
