// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Counted workers use disjoint ordinal intervals for every iteration.
// A stream has no fixed launch budget. In that case number the lexical
// sites once, with a fresh traversal of each interval on loop entry.
// Each child still gets a private snapshot and a distinct live slot.
func (p *childLaunch) planLoops(fn *ir.Func, loops []childRange) bool {
	for _, span := range loops {
		switch loop := span.loop.(type) {
		case *ir.ForStmt:
			p.stream = true
		case *ir.RangeStmt:
			if childLimit(loop) < 0 {
				p.stream = true
			}
		}
	}
	if p.stream {
		p.cycles = loops
		return true
	}
	for _, span := range loops {
		if !workerKey(fn, span.loop.(*ir.RangeStmt)) {
			return false
		}
	}
	var ok bool
	p.indices, ok = childIndices(len(p.sites), loops)
	return ok
}

func (r childRange) body() *ir.Nodes {
	switch loop := r.loop.(type) {
	case *ir.ForStmt:
		return &loop.Body
	case *ir.RangeStmt:
		return &loop.Body
	}
	return nil
}

// Install the marker after lowering so it precedes even an inserted
// cancellation poll. A continue reaches the marker on the next trip.
// An enclosing loop also resets all nested intervals, including ones
// that the previous trip skipped.
func (p childLaunch) markLoops() {
	for _, r := range p.cycles {
		pos := r.loop.Pos()
		args := ir.Nodes{ir.NewInt(pos, int64(r.first+1)), ir.NewInt(pos, int64(r.end))}
		r.body().Prepend(typecheck.Call(pos, typecheck.LookupRuntime("ownershipChildLoop"), args, false))
	}
}

// The caller reconstructs loop identities and intervals from the lowered
// guards, then counts all markers, including those in hidden operands.
func (p childLaunch) validLoops(loops []childRange) bool {
	if len(p.cycles) == 0 {
		indices, ok := childIndices(len(p.sites), loops)
		return ok && slices.EqualFunc(indices, p.indices, childIndex.equal)
	}
	if !p.stream || p.indices != nil || !slices.Equal(loops, p.cycles) {
		return false
	}
	for _, r := range loops {
		body := r.body()
		if body == nil || len(*body) == 0 {
			return false
		}
		call, ok := (*body)[0].(*ir.CallExpr)
		if !ok || !plainRuntimeCall(call, "ownershipChildLoop", 2) ||
			!integerLiteral(call.Args[0], int64(r.first+1)) || !integerLiteral(call.Args[1], int64(r.end)) {
			return false
		}
	}
	return true
}
