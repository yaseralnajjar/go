// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
)

// A counting pass can reserve storage before a second pass fills it.
// Bound the number of elements independently of any later writes.
// Start at a top-level definition so every path to the make goes
// through the same initialization and at most one copy of each range.
func rangeCountSize(fn *ir.Func, at *ir.AssignStmt, m *ir.MakeExpr) bool {
	length, capacity := variableSlice(m)
	x, ok := capacity.(*ir.Name)
	if !ok || length != capacity && !integerLiteral(length, 0) || x.Class != ir.PAUTO || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() {
		return false
	}
	end := slices.Index(fn.Body, ir.Node(at))
	if end < 0 || writesIndices(at.Init(), x, nil) {
		return false
	}
	// Walk backwards to the most recent unconditional reset. Subtract
	// each contribution from the budget so neither sum nor product wraps.
	remaining := maxOwnedBytes / m.Type().Elem().Size()
	counted := false
	for i := end - 1; i >= 0; i-- {
		stmt := fn.Body[i]
		if reset, ok := stmt.(*ir.AssignStmt); ok && reset.X == x {
			if reset.Y == nil {
				return counted
			}
			initial := countLimit(reset.Y)
			return counted && initial >= 0 && initial <= remaining
		}
		loop, ok := stmt.(*ir.RangeStmt)
		if !ok {
			if ir.Any(stmt, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE || writesIndex(n, x, nil) }) {
				return false
			}
			continue
		}
		if writesIndex(loop, x, nil) || writesIndices(loop.Init(), x, nil) || ir.Any(loop.X, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE || writesIndex(n, x, nil) }) {
			return false
		}
		if !writesIndices(loop.Body, x, nil) {
			continue
		}
		trips := indexIntervals(nil).rangeLimit(loop)
		switch t := loop.X.Type(); {
		case view(t) && t.Elem().Size() > 0:
			trips = maxOwnedBytes / t.Elem().Size()
		case t.IsString():
			trips = maxOwnedBytes
		}
		if trips <= 0 {
			return false
		}
		step, ok := rangeGrowth(loop, x, remaining/trips)
		if !ok {
			return false
		}
		remaining -= step * trips
		counted = true
	}
	return false
}

// Find the largest total increment along a single iteration. Make
// both break and continue terminal here. At a join take the larger
// contribution, never the sum of mutually exclusive alternatives.
func rangeGrowth(loop *ir.RangeStmt, x *ir.Name, limit int64) (int64, bool) {
	g := newForwardGraph()
	f := g.forward
	f.events = make(map[ir.Node]*flowPoint)
	for _, stmt := range loop.Body {
		if ir.Any(stmt, func(n ir.Node) bool {
			if n.Op() == ir.OCLOSURE {
				return true
			}
			if !writesIndex(n, x, nil) {
				return false
			}
			step, ok := n.(*ir.AssignOpStmt)
			if !ok || step.AsOp != ir.OADD || len(step.Init()) != 0 || len(step.Y.Init()) != 0 || bound(step.Y, -1) < 0 {
				return true
			}
			f.events[n] = nil
			return false
		}) {
			return 0, false
		}
	}
	exit := new(flowPoint)
	entry := g.list(loop.Body, exit, flowTargets{}.enter(loop.Label, exit, exit))
	if !g.valid {
		return 0, false
	}
	for n, p := range f.events {
		if p == nil || f.stmt[p] != n {
			return 0, false
		}
	}
	// A negative mark denotes an active path. Nested cycles need a
	// separate iteration bound and cannot reuse the outer range's limit.
	costs := make(map[*flowPoint]int64)
	var cost func(*flowPoint) int64
	cost = func(p *flowPoint) int64 {
		if v, ok := costs[p]; ok {
			return v
		}
		costs[p] = -1
		var n int64
		for _, q := range f.next[p] {
			k := cost(q)
			if k < 0 {
				return -1
			}
			n = max(n, k)
		}
		if step, ok := f.stmt[p].(*ir.AssignOpStmt); ok && step.X == x {
			k := bound(step.Y, -1)
			if k < 0 || k > limit-n {
				return -1
			}
			n += k
		}
		costs[p] = n
		return n
	}
	n := cost(entry)
	return n, n >= 0
}
