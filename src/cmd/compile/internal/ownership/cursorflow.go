// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"maps"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Keep a control decision and an error test separate. A projected
// return can use a boolean to join exits and an error to distinguish
// a failed transfer from one that reset a cursor. Forgetting either
// fact loses precision but never removes an incoming edge.
type cursorPath struct {
	at     *flowPoint
	flag   *ir.Name
	yes    bool
	err    *ir.Name
	failed bool
	// Partition on a tested slice so an empty nil path does not
	// erase length facts from paths that allocated a backing store.
	header  *ir.Name
	present bool
}

func (a *cursorAnalysis) transfer(path *cursorPath, o cursorOrder, n ir.Node) {
	if n == nil {
		return
	}
	var dst *ir.Name
	directWrites(n, func(x *ir.Name) {
		if !a.names.Has(x) {
			return
		}
		if path.header == x {
			path.header, path.present = nil, false
		}
		if path.err == x {
			path.err, path.failed = nil, false
		}
		if path.flag == x {
			path.flag = nil
			path.yes = false
		}
		if _, tuple := n.(*ir.AssignListStmt); tuple {
			o.forget(x)
		} else if _, step := n.(*ir.RangeStmt); step {
			o.forget(x)
		} else {
			dst = x
		}
	})
	if as, ok := n.(*ir.AssignListStmt); ok {
		if width, ok := a.widths[as]; ok {
			positive := width.hi != nil && o.measure(width.dst, width.lo, width.hi)
			o.add(nil, width.dst, width.progress && positive)
		}
		return
	}
	if dst == nil {
		return
	}
	as, _ := n.(*ir.AssignStmt)
	if dst.Type() == types.ErrorType {
		// A path can carry several nil errors while another error
		// controls a loop. Only a plain copy preserves this fact.
		var rhs ir.Node
		if as != nil && as.Y != nil && len(as.Y.Init()) == 0 {
			rhs = as.Y
		}
		nilError := rhs != nil && (ir.IsNil(rhs) || o.nilError(rhs))
		o.forget(dst)
		if nilError {
			o[cursorRelation{kind: cursorNil, width: dst}] = false
		}
		if rhs != nil {
			if src, ok := rhs.(*ir.Name); ok && src.Type() == types.ErrorType && a.names.Has(src) {
				o.equal(dst, src)
				if o.sameError(path.err, src) {
					path.err = dst
				}
			} else if a.live[path.at].Has(dst) {
				// A package sentinel is immutable and non-nil. No
				// such inference is valid for an arbitrary interface.
				if _, known := sentinelName(rhs); known || ir.IsNil(rhs) {
					path.err, path.failed = dst, known
				}
			}
		}
		return
	}
	if dst.Type().IsBoolean() {
		if as != nil && as.Y != nil && ir.IsConst(as.Y, constant.Bool) && a.live[path.at].Has(dst) {
			path.flag, path.yes = dst, ir.BoolVal(as.Y)
		}
		return
	}
	if cursorHeaderType(dst.Type()) {
		// Evaluate both endpoints before replacing the destination.
		// A successful slice has positive length exactly when the
		// high endpoint is strictly greater than the low endpoint.
		var nonempty bool
		var upper *ir.Name
		if as != nil {
			if s, ok := as.Y.(*ir.SliceExpr); ok {
				lo, hi, known := a.window(s)
				nonempty = known && o.holds(lo, hi, true)
				if known && hi != dst {
					upper = hi
				}
			}
		}
		o.forget(dst)
		if as != nil {
			switch v := as.Y.(type) {
			case *ir.MakeExpr:
				if v.Op() == ir.OMAKESLICE {
					o.add(nil, dst, bound(v.Len, -1) > 0)
					// make returns a non-nil slice even at length zero.
					// The length operand must still denote the same value
					// when the result header is committed.
					if size, ok := a.operand(v.Len); ok && size != dst && (v.Cap == nil || stableOffset(v.Cap)) {
						o.equal(dst, size)
					}
					if a.tested.Has(dst) {
						path.header, path.present = dst, true
					}
				}
			case *ir.Name:
				if a.names.Has(v) && cursorHeaderType(v.Type()) && v != dst {
					o.equal(dst, v)
				}
			case nil, *ir.NilExpr:
				o.equal(dst, nil)
				if a.tested.Has(dst) {
					path.header, path.present = dst, false
				}
			}
		}
		o.add(nil, dst, nonempty)
		// A successful slice has nonnegative low, so its length
		// cannot exceed the original high endpoint.
		if upper != nil {
			o.add(dst, upper, false)
		}
		return
	}
	op, compound := n.(*ir.AssignOpStmt)
	if compound && op.AsOp == ir.OADD && (a.advanceIndex(o, dst, op.Y) || a.advanceCopy(o, dst, op.Y)) {
		return
	}
	one := compound && op.AsOp == ir.OADD && integerLiteral(op.Y, 1)
	if width := cursorDelta(n, dst, ir.OADD); one || width != nil && a.names.Has(width) {
		if o.advance(dst, width, one) {
			return
		}
	}
	if compound && op.AsOp == ir.OSUB && len(op.Y.Init()) == 0 && o.covers(dst, bound(op.Y, -1)) {
		o.decrease(dst)
		o.add(nil, dst, false)
		return
	}
	if width := cursorDelta(n, dst, ir.OSUB); width != nil && a.names.Has(width) && o.holds(nil, width, false) && o.holds(width, dst, false) {
		zero := o.holds(dst, width, false)
		positive := o.holds(width, dst, true)
		// A slide consumes the measured prefix. Remember any
		// stricter bounds on the distance before killing its endpoints.
		type bound struct {
			end    *ir.Name
			strict bool
		}
		var lower []*ir.Name
		var limits []bound
		for p, strict := range o {
			if p.kind == cursorBound && p.lo == width && p.hi == dst && p.width != nil && p.width != dst {
				// lo + count <= hi implies count <= hi - lo.
				lower = append(lower, p.width)
			}
			if p.kind == cursorLimit && p.lo == width && p.hi == dst && p.width != dst {
				limits = append(limits, bound{p.width, strict})
			}
		}
		o.decrease(dst)
		o.add(nil, dst, positive)
		for _, start := range lower {
			o.add(start, dst, false)
		}
		for _, limit := range limits {
			o.add(dst, limit.end, limit.strict)
		}
		if zero {
			o.equal(nil, dst)
		}
		return
	}
	if as != nil {
		if end := a.reverseEnd(o, as.Y); end != nil && end != dst {
			o.forget(dst)
			o.add(nil, dst, false)
			o.add(dst, end, true)
			return
		}
		if expr, ok := as.Y.(*ir.BinaryExpr); ok && (a.difference(o, dst, expr) || a.sum(o, dst, expr)) {
			return
		}
		if add, ok := intSum(as.Y); ok && (add.X == dst && a.advanceCopy(o, dst, add.Y) || add.Y == dst && a.advanceCopy(o, dst, add.X)) {
			return
		}
		if src, ok := a.operand(as.Y); ok && src != dst {
			o.assignCursor(dst, src)
			return
		}
	}
	o.forget(dst)
	if as == nil {
		return
	}
	if as.Y == nil {
		o.equal(dst, nil)
		return
	}
	a.indexValue(o, dst, as.Y)
	if as.Y.Type() == types.Types[types.TINT] && ir.IsConst(as.Y, constant.Int) && ir.Int64Val(as.Y) > 0 {
		k := ir.Int64Val(as.Y)
		o.add(nil, dst, true)
		// Preserve the common order when different branches select
		// different constants, each covered by the current length.
		for x := range a.live[path.at] {
			if view(x.Type()) && o.covers(x, k) {
				o.add(dst, x, false)
			}
		}
	}
	if cp, ok := as.Y.(*ir.BinaryExpr); ok && cp.Op() == ir.OCOPY {
		// Both windows bound the result, even if the first is empty.
		positive := true
		for _, arg := range []ir.Node{cp.X, cp.Y} {
			lo, hi, ok := a.window(arg)
			positive = ok && o.measure(dst, lo, hi) && positive
		}
		o.add(nil, dst, positive)
	}
}

// A tuple call is evaluated in its own initializer. Keep the input
// endpoints live until the corresponding result is stored. The width
// can outlive both endpoints, but the relation cannot.
type cursorWidth struct {
	lo, hi, dst *ir.Name
	progress    bool
}

func (a *cursorAnalysis) tupleWidth(fn *ir.Func, as *ir.AssignListStmt) (cursorWidth, bool) {
	if as.Op() != ir.OAS2 || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
		return cursorWidth{}, false
	}
	index := 0
	var input countInput
	if len(as.Lhs) == 2 {
		input = tupleCount(as.Rhs)
	}
	if input.arg == nil && typecheck.Target != nil {
		call := lengthTuple(fn, as.Rhs)
		if call == nil {
			return cursorWidth{}, false
		}
		width := typecheck.Target.OwnershipSummaries[directTarget(call)].Length
		if width == nil {
			return cursorWidth{}, false
		}
		index = width.Result
		input.arg, _ = lengthArgument(call, typecheck.Target, index)
		input.length = *width
	}
	if input.arg == nil || input.needsElement || !input.length.Nonnegative {
		return cursorWidth{}, false
	}
	x, ok := as.Lhs[index].(*ir.Name)
	if !ok || !a.names.Has(x) || x.Type() != types.Types[types.TINT] || slices.Contains(as.Lhs[index+1:], ir.Node(x)) {
		return cursorWidth{}, false
	}
	// Each endpoint denotes the value before all tuple stores.
	w := cursorWidth{dst: x, progress: input.length.Progress}
	lo, hi, ok := a.window(input.arg)
	if ok && !slices.Contains(as.Lhs, ir.Node(lo)) && !slices.Contains(as.Lhs, ir.Node(hi)) {
		w.lo, w.hi = lo, hi
	}
	return w, true
}

// Decreasing a cursor preserves its upper bounds. Exact widths,
// offsets and lower bounds describe the old position and must die.
func (o cursorOrder) decrease(dst *ir.Name) {
	for pair := range o {
		if pair.width == dst || pair.offset == dst || pair.hi == dst || pair.lo == dst && pair.width != nil {
			delete(o, pair)
		}
	}
}

// Assigning a smaller width preserves the upper bound on its sum
// with an unchanged cursor. Exact width survives only an equal copy.
// Collect the facts first, so a newly installed bound can never be
// mistaken for a constraint on the previous generation of dst.
func (o cursorOrder) assignCursor(dst, src *ir.Name) {
	var saved cursorOrder
	for span, exact := range o {
		if span.kind != cursorBound || span.width == nil || span.lo == dst || span.hi == dst || !o.holds(src, span.width, false) {
			continue
		}
		exact = exact && o.holds(span.width, src, false)
		span.width = dst
		if saved == nil {
			saved = make(cursorOrder)
		}
		saved[span] = saved[span] || exact
	}
	o.forget(dst)
	o.equal(dst, src)
	maps.Copy(o, saved)
}

// A path carries only relations between live values. Losing a dead
// intermediate does not lose its consequences for surviving endpoints.
func (a *cursorAnalysis) trim(path *cursorPath, o cursorOrder) {
	live := a.live[path.at]
	if !live.Has(path.header) {
		path.header, path.present = nil, false
	}
	if !live.Has(path.err) {
		path.err, path.failed = nil, false
	}
	if !live.Has(path.flag) {
		path.flag = nil
		path.yes = false
	}
	for p := range o {
		if p.lo != nil && !live.Has(p.lo) || p.hi != nil && !live.Has(p.hi) || p.width != nil && !live.Has(p.width) || p.offset != nil && !live.Has(p.offset) {
			delete(o, p)
		}
	}
}

func (o cursorOrder) nilError(n ir.Node) bool {
	x, ok := n.(*ir.Name)
	if !ok || x.Type() != types.ErrorType {
		return false
	}
	_, known := o[cursorRelation{kind: cursorNil, width: x}]
	return known
}

// Equality with a known non-nil sentinel implies a failed call.
// Inequality says nothing about nilness.
func (a *cursorAnalysis) equalSentinel(test *ir.BinaryExpr, yes bool) *ir.Name {
	if test.Op() != ir.OEQ && test.Op() != ir.ONE || (test.Op() == ir.OEQ) != yes ||
		len(test.Init()) != 0 || len(test.X.Init()) != 0 || len(test.Y.Init()) != 0 {
		return nil
	}
	x, y := test.X, test.Y
	if _, known := sentinelName(x); known {
		x = y
	} else if _, known := sentinelName(y); !known {
		return nil
	}
	if v, ok := x.(*ir.Name); ok && v.Type() == types.ErrorType && a.names.Has(v) {
		return v
	}
	return nil
}

func (a *cursorAnalysis) solve(r *reachingValues) map[cursorPath]cursorOrder {
	first := cursorPath{at: r.entry}
	start := make(cursorOrder)
	for x := range a.names {
		if x.Class == ir.PPARAM && cursorHeaderType(x.Type()) {
			start.add(nil, x, false)
		}
	}
	incoming := map[cursorPath]cursorOrder{first: start}
	work := []cursorPath{first}
	for len(work) != 0 {
		path := work[0]
		work = work[1:]
		p := path.at
		out := maps.Clone(incoming[path])
		a.transfer(&path, out, r.flow.stmt[p])
		edges := r.flow.next[p]
		for i, next := range edges {
			state := out
			if len(edges) > 1 {
				state = maps.Clone(out)
			}
			dest := path
			if len(edges) == 2 {
				switch cond := r.flow.predicate[p].(type) {
				case *ir.BinaryExpr:
					if x, ok := nilOperand(cond).(*ir.Name); ok && a.tested.Has(x) {
						present := (cond.Op() == ir.ONE) == (i == 0)
						if path.header == x && path.present != present {
							continue
						}
						dest.header, dest.present = x, present
						if !present {
							state.equal(x, nil)
						}
					} else if ok && x.Type() == types.ErrorType && a.names.Has(x) {
						failed := (cond.Op() == ir.ONE) == (i == 0)
						if state.sameError(path.err, x) && path.failed != failed {
							continue
						}
						dest.err, dest.failed = x, failed
					} else if x := a.equalSentinel(cond, i == 0); x != nil {
						if state.nilError(x) || state.sameError(path.err, x) && !path.failed {
							continue
						}
						dest.err, dest.failed = x, true
					} else if !a.assume(state, cond, i == 0) {
						continue
					}
				case *ir.Name:
					if a.names.Has(cond) && cond.Type().IsBoolean() {
						if path.flag == cond && path.yes != (i == 0) {
							continue
						}
						dest.flag, dest.yes = cond, i == 0
					}
				}
			}
			a.joinStarts(state)
			a.trim(&dest, state)
			dest.at = next
			if old := incoming[dest]; old == nil {
				incoming[dest] = state
			} else if !old.meet(state) {
				continue
			}
			work = append(work, dest)
		}
	}
	return incoming
}

func (a *cursorAnalysis) graph(fn *ir.Func, sites map[ir.Node]*flowPoint, loops map[*ir.ForStmt]loopEdges) *reachingValues {
	var flow *flowGraph
	var values valueFlow
	values.loops = loops
	if loops == nil {
		values.rangeOwner = fn
	}
	r := values.region(fn, sites, func(g *flowGraph) *flowPoint {
		flow = g
		for _, x := range fn.Dcl {
			if x.Curfn == fn && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) && !x.AutoTemp() && !x.Addrtaken() && !x.IsClosureVar() &&
				(x.Type() == types.Types[types.TINT] || x.Type().IsBoolean() || x.Type() == types.ErrorType || cursorHeaderType(x.Type())) {
				g.uses[x] = nil
			}
		}
		return g.list(fn.Body, new(flowPoint), flowTargets{})
	})
	if r == nil {
		return nil
	}
	a.live = make(map[*flowPoint]ir.NameSet)
	for x := range flow.uses {
		if r.blocked[x] {
			continue
		}
		a.names.Add(x)
	}
	for _, cond := range r.flow.predicate {
		if x, ok := nilOperand(cond).(*ir.Name); ok && a.names.Has(x) && view(x.Type()) {
			a.tested.Add(x)
		}
	}
	if loops == nil {
		a.measureWidths(fn, r, flow)
	}
	for x := range a.names {
		flow.liveOut(x, func(p *flowPoint) {
			names := a.live[p]
			names.Add(x)
			a.live[p] = names
		})
	}
	for site := range sites {
		if s, ok := site.(*ir.SliceExpr); ok {
			if start, ok := a.computedStart(s); ok {
				a.starts = append(a.starts, start)
			}
		}
	}
	return r
}

func (a *cursorAnalysis) measureWidths(fn *ir.Func, r *reachingValues, flow *flowGraph) {
	for p, stmt := range r.flow.stmt {
		as, ok := stmt.(*ir.AssignListStmt)
		if !ok {
			continue
		}
		if w, ok := a.tupleWidth(fn, as); ok {
			if a.widths == nil {
				a.widths = make(map[*ir.AssignListStmt]cursorWidth)
			}
			a.widths[as] = w
			for _, x := range []*ir.Name{w.lo, w.hi} {
				if x != nil {
					flow.uses[x] = append(flow.uses[x], p)
				}
			}
		}
	}
}
