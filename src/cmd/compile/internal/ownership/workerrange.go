// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"iter"
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// launchIndex also admits an unregistered worker after per-iteration
// input evaluation. The range key selects its capture slot. A returning
// caller can abandon the remaining launches, but no path may change
// the key, skip a slot and carry on, or launch twice with the same key.
// Counted joins have a separate, stricter proof of their inputs.
func (c *taskChecks) launchIndex(loop *ir.RangeStmt) int {
	if n := c.inputs[loop]; n != 0 || loop == nil || len(loop.Body) < 2 || loop.Body[0].Op() == ir.OGO {
		return n
	}
	last := len(loop.Body) - 1
	launch, ok := loop.Body[last].(*ir.GoDeferStmt)
	if !ok || launch.Op() != ir.OGO || c.launches[launch] != nil || c.batches[loop] != nil {
		return 0
	}
	key, _ := loop.Key.(*ir.Name)
	if key != nil && !ir.IsBlank(key) && (!loop.Def || key.Defn != loop || key.Addrtaken()) {
		return 0
	}
	for _, stmt := range loop.Body[:last] {
		if ir.Any(stmt, func(n ir.Node) bool {
			switch n.Op() {
			case ir.OGO, ir.OGOTO, ir.OLABEL, ir.OBREAK, ir.OCONTINUE:
				return true
			}
			return key != nil && !ir.IsBlank(key) && writesIndex(n, key, nil)
		}) {
			return 0
		}
	}
	return last
}

// The first launch can use the range key even if later statements
// change it. A following receive is not a join.
func (c *taskChecks) workerLaunch(n ir.Node) (*ir.GoDeferStmt, *ir.RangeStmt) {
	loop, _ := n.(*ir.RangeStmt)
	if loop != nil {
		start := c.launchIndex(loop)
		if start >= len(loop.Body) {
			return nil, nil
		}
		n = loop.Body[start]
	}
	launch, ok := n.(*ir.GoDeferStmt)
	if !ok || launch.Op() != ir.OGO {
		return nil, nil
	}
	return launch, loop
}

// checkLaunchInputs replays the prefix after promotion. Every input must
// be private to this iteration. No operation may change the range key,
// observe shared storage, fault or alter the number of registrations.
func (c *taskChecks) checkLaunchInputs() {
	for loop, start := range c.inputs {
		var locals ir.NameSet
		if key, ok := loop.Key.(*ir.Name); ok && loop.Def && key.Defn == loop {
			locals.Add(key)
		}
		var check func(ir.Node) bool
		check = func(n ir.Node) bool {
			if block, ok := n.(*ir.BlockStmt); ok {
				if len(block.Init()) != 0 {
					return false
				}
				for _, stmt := range block.List {
					if !check(stmt) {
						return false
					}
				}
				return true
			}
			as, ok := n.(*ir.AssignStmt)
			if !ok || as.Op() != ir.OAS || !stableOffset(as.Y) {
				return false
			}
			x, ok := as.X.(*ir.Name)
			if !ok || x.Class != ir.PAUTO || x.Addrtaken() || x.IsClosureVar() || x == loop.Key || !x.Type().IsInteger() {
				return false
			}
			if ir.Any(as.Y, func(v ir.Node) bool {
				y, ok := v.(*ir.Name)
				return ok && (!locals.Has(y) || y.Addrtaken() || !y.Type().IsInteger())
			}) {
				return false
			}
			if as.Def && x.Defn == as && recordDecl(as, x) {
				locals.Add(x)
				return true
			}
			return !as.Def && len(as.Init()) == 0 && locals.Has(x)
		}
		if start >= len(loop.Body) {
			reject(loop, "missing worker launch")
			continue
		}
		for _, n := range loop.Body[:start] {
			if !check(n) {
				reject(n, "WaitGroup launch inputs require private integer expressions or proven local borrows")
				break
			}
		}
	}
}

// launchesIn enumerates the sites that can use one range key. Only
// a complete run of registered WaitGroup.Go calls can extend beyond
// the first statement. Their arguments are lifted captures, so there
// is no intervening user code that can change the key or leave the
// loop. Preserve the original loop and reserve distinct slots per site.
func (c *taskChecks) launchesIn(stmt ir.Node) iter.Seq2[*ir.GoDeferStmt, *ir.RangeStmt] {
	return func(yield func(*ir.GoDeferStmt, *ir.RangeStmt) bool) {
		first, loop := c.workerLaunch(stmt)
		start := c.inputs[loop]
		if first == nil {
			return
		}
		if loop == nil || start == 0 && (len(loop.Body) == 1 || c.launches[first] == nil) {
			yield(first, loop)
			return
		}
		for _, n := range loop.Body[start:] {
			g, ok := n.(*ir.GoDeferStmt)
			if !ok || g.Op() != ir.OGO || len(g.Init()) != 0 || c.launches[g] == nil {
				return
			}
		}
		for _, n := range loop.Body[start:] {
			if !yield(n.(*ir.GoDeferStmt), loop) {
				return
			}
		}
	}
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

// A launch needs a stable iteration number even if the source omits
// the index. Preserve Go's key type, including named integer types.
func workerKey(fn *ir.Func, loop *ir.RangeStmt) bool {
	if loop.Key == nil || ir.IsBlank(loop.Key) {
		t := loop.X.Type()
		if !t.IsInteger() {
			t = types.Types[types.TINT]
		}
		loop.Key = typecheck.TempAt(loop.Pos(), fn, t)
		return true
	}
	key, ok := loop.Key.(*ir.Name)
	return ok && loop.Def && key.Defn == loop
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
	if !workerValue(r) {
		return -1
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

func workerValue(r *ir.RangeStmt) bool {
	if r.Value == nil || ir.IsBlank(r.Value) {
		return true
	}
	v, ok := r.Value.(*ir.Name)
	return ok && r.Def && v.Defn == r && !v.Addrtaken() && !v.IsClosureVar()
}

func stableWorkerLocal(x *ir.Name) bool {
	return x.Class == ir.PAUTO && x.Curfn != nil && !x.Addrtaken() && !x.IsClosureVar() && !x.AutoTemp() && stableIntegerBinding(x, nil)
}

// workerTrips identifies the integer that determines the number of
// launches. A successful range over buf[:n] has exactly n iterations.
// The ordinary slice checks still validate the bounds and keep buf live.
// For a saved view both its header and the original count must be stable.
func workerTrips(r *ir.RangeStmt) ir.Node {
	if r.Label != nil || r.X == nil || len(r.X.Init()) != 0 {
		return nil
	}
	if r.X.Type().IsInteger() && r.Value == nil {
		return r.X
	}
	if !r.X.Type().IsSlice() || !scalar(r.X.Type().Elem()) || !workerValue(r) {
		return nil
	}
	v := r.X
	if x, ok := v.(*ir.Name); ok {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x || !stableWorkerLocal(x) {
			return nil
		}
		v = as.Y
	}
	s, ok := v.(*ir.SliceExpr)
	if !ok || s.Op() != ir.OSLICE && s.Op() != ir.OSLICEARR || len(s.Init()) != 0 || bound(s.Low, 0) != 0 || s.Max != nil {
		return nil
	}
	n, ok := s.High.(*ir.Name)
	if !ok || !n.Type().IsInteger() || !stableWorkerLocal(n) {
		return nil
	}
	return n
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

// The sole continuing arm dominates subsequent launches in this
// block. Replay its comparisons during planning. The body checker
// independently verifies them before indexing the capture array.
func (c *checker) launchGuard(n ir.Node) {
	guard, ok := n.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 {
		return
	}
	thenExits, elseExits := exitsArm(guard.Body), exitsArm(guard.Else)
	if thenExits != elseExits {
		edgeComparisons(guard.Cond, elseExits, c.compareBounds)
	}
}

// A direct launch needs space for at most this many snapshots. Unlike
// WaitGroup accounting, fewer iterations (including zero) are fine.
// Negative integer bounds also execute zero iterations.
func (c *checker) workerLimit(n ir.Node) int64 {
	if n == nil || !n.Type().IsInteger() || len(n.Init()) != 0 {
		return -1
	}
	_, high := c.integerBounds(n)
	if x, ok := n.(*ir.Name); ok && x.Curfn != c.fn {
		return -1
	}
	return workerCeiling(n, high)
}

// Combine a control-flow bound with limits inherent in the expression
// and its type. A parent worker can use these limits even before its
// body has been checked.
func workerCeiling(n ir.Node, high int64) int64 {
	if bits := 8 * n.Type().Size(); bits < 64 {
		if n.Type().IsSigned() {
			bits--
		}
		high = min(high, 1<<bits-1)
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
