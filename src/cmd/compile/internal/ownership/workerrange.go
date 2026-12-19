// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"math"
)

// Only the first statement in a range may launch. Its capture index
// comes from the range, before any user code can change the key. A
// following receive is not a join. Reserve every capture and count all
// descendants even if a later branch exits the loop.
func workerLaunch(n ir.Node) (*ir.GoDeferStmt, *ir.RangeStmt) {
	loop, _ := n.(*ir.RangeStmt)
	if loop != nil && len(loop.Body) != 0 {
		n = loop.Body[0]
	}
	launch, ok := n.(*ir.GoDeferStmt)
	if !ok || launch.Op() != ir.OGO {
		return nil, nil
	}
	return launch, loop
}

// A send or receive after a launch may let workers finish before the
// next iteration. Cache only stacks the scheduler has already retired.
// The capture slots and logical worker IDs remain distinct.
func workerExchangeLoop(loop *ir.RangeStmt) bool {
	if loop == nil || len(loop.Body) < 2 {
		return false
	}
	for _, stmt := range loop.Body[1:] {
		if ir.Any(stmt, func(n ir.Node) bool { return n.Op() == ir.OSEND || n.Op() == ir.ORECV }) {
			return true
		}
	}
	return false
}

// workerIterations is shared by WaitGroup accounting and the capture
// layout. Preserve the original range statement so Go still copies an
// array and reads slice elements at the start of each iteration.
func workerIterations(r *ir.RangeStmt) int64 {
	if r.Label != nil || len(r.X.Init()) != 0 {
		return -1
	}
	if r.X.Type().IsInteger() && r.Value == nil {
		return bound(r.X, -1)
	}
	x, ok := r.X.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.IsClosureVar() || x.AutoTemp() {
		return -1
	}
	t := x.Type()
	if !t.IsArray() && !t.IsSlice() || !scalar(t.Elem()) {
		return -1
	}
	if r.Value != nil && !ir.IsBlank(r.Value) {
		v, ok := r.Value.(*ir.Name)
		if !ok || !r.Def || v.Defn != r || v.Addrtaken() || v.IsClosureVar() {
			return -1
		}
	}
	if t.IsArray() {
		return t.NumElem()
	}
	// Use the initialized length, never the capacity or the current
	// number of distinct stores. No write may replace the slice header.
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || as.X != x || !as.Def || ir.Reassigned(x) {
		return -1
	}
	return taskSliceLength(as.Y)
}

func taskSliceLength(n ir.Node) int64 {
	if n == nil || len(n.Init()) != 0 {
		return -1
	}
	switch n := n.(type) {
	case *ir.MakeExpr:
		if n.Op() == ir.OMAKESLICE && n.Len != nil && len(n.Len.Init()) == 0 &&
			(n.Cap == nil || len(n.Cap.Init()) == 0 && bound(n.Cap, -1) >= bound(n.Len, -1)) {
			return bound(n.Len, -1)
		}
	case *ir.CompLitExpr:
		if n.Op() == ir.OSLICELIT && n.Prealloc == nil {
			return n.Len
		}
	}
	return -1
}

// Only a fallthrough past an unconditional return dominates later
// launches. Record the same integer comparisons used in ordinary bodies.
func (c *checker) launchGuard(n ir.Node) {
	guard, ok := n.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Body) != 1 || guard.Body[0].Op() != ir.ORETURN || len(guard.Else) != 0 {
		return
	}
	edgeComparisons(guard.Cond, false, c.compareBounds)
}

// A direct launch needs space for at most this many snapshots. Unlike
// WaitGroup accounting, fewer iterations (including zero) are fine.
// Negative integer bounds also execute zero iterations.
func (c *checker) workerLimit(n ir.Node) int64 {
	if n == nil || !n.Type().IsInteger() || len(n.Init()) != 0 {
		return -1
	}
	_, high := c.integerBounds(n)
	// An unchanged narrow count can have a useful bound even when
	// there is no explicit comparison in the caller.
	if bits := 8 * n.Type().Size(); bits < 64 {
		if n.Type().IsSigned() {
			bits--
		}
		high = min(high, 1<<bits-1)
	}
	if x, ok := n.(*ir.Name); ok && x.Curfn != c.fn {
		return -1
	}
	high = min(high, tripCeiling(n))
	if high == math.MaxInt64 {
		return -1
	}
	return high
}

// tripCeiling is an upper bound independent of the incoming control
// flow. Both defer registration and worker capture can reserve slots
// for a clamped count without evaluating the count a second time.
func tripCeiling(n ir.Node) int64 {
	if x, ok := n.(*ir.Name); ok && x.Class == ir.PAUTO && !x.IsClosureVar() && !x.Addrtaken() && !ir.Reassigned(x) {
		if v := ir.StaticValue(x); v != x && types.Identical(x.Type(), v.Type()) && len(v.Init()) == 0 {
			n = v
		}
	}
	high := int64(math.MaxInt64)
	if k := bound(n, -1); k >= 0 {
		return k
	}
	switch n.Op() {
	case ir.OMIN:
		for _, arg := range n.(*ir.CallExpr).Args {
			if k := bound(arg, -1); k >= 0 {
				high = min(high, k)
			}
		}
	case ir.OAND:
		mask := n.(*ir.BinaryExpr)
		for _, arg := range []ir.Node{mask.X, mask.Y} {
			if k := bound(arg, -1); k >= 0 {
				high = min(high, k)
			}
		}
	}
	return high
}
