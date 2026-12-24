// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"maps"

	"cmd/compile/internal/ir"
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
		if as.Op() == ir.OAS2 && len(as.Lhs) == 2 {
			x, ok := as.Lhs[0].(*ir.Name)
			if ok && a.names.Has(x) && x.Type() == types.Types[types.TINT] && as.Lhs[1] != x {
				input := tupleCount(as.Rhs)
				if input.arg != nil && !input.needsElement && input.length.Nonnegative {
					a.measure(o, x, input.arg)
				}
			}
		}
		return
	}
	if dst == nil {
		return
	}
	as, _ := n.(*ir.AssignStmt)
	if dst.Type() == types.ErrorType {
		// Only a plain copy can carry a test to the next binding.
		// A conversion can change the nilness of an interface.
		o.forget(dst)
		if as != nil && as.Y != nil && len(as.Y.Init()) == 0 {
			if src, ok := as.Y.(*ir.Name); ok && src.Type() == types.ErrorType && a.names.Has(src) {
				o.equal(dst, src)
				if o.sameError(path.err, src) {
					path.err = dst
				}
			} else if a.live[path.at].Has(dst) {
				// A package sentinel is immutable and non-nil. No
				// such inference is valid for an arbitrary interface.
				if _, known := sentinelName(as.Y); known || ir.IsNil(as.Y) {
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
	if view(dst.Type()) {
		// Evaluate both endpoints before replacing the destination.
		// A successful slice has positive length exactly when the
		// high endpoint is strictly greater than the low endpoint.
		var nonempty bool
		if as != nil {
			if s, ok := as.Y.(*ir.SliceExpr); ok {
				lo, hi, known := a.window(s)
				nonempty = known && o.holds(lo, hi, true)
			}
		}
		o.forget(dst)
		if as != nil {
			switch v := as.Y.(type) {
			case *ir.MakeExpr:
				o.add(nil, dst, v.Op() == ir.OMAKESLICE && bound(v.Len, -1) > 0)
			case *ir.Name:
				if a.names.Has(v) && view(v.Type()) {
					o.equal(dst, v)
				}
			}
		}
		o.add(nil, dst, nonempty)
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
	if as == nil || as.Y == nil {
		return
	}
	a.indexValue(o, dst, as.Y)
	if as.Y.Type() == types.Types[types.TINT] && ir.IsConst(as.Y, constant.Int) && ir.Int64Val(as.Y) > 0 {
		o.add(nil, dst, true)
	}
	if cp, ok := as.Y.(*ir.BinaryExpr); ok && cp.Op() == ir.OCOPY {
		a.measure(o, dst, cp.X, cp.Y)
	}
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

func (a *cursorAnalysis) solve(r *reachingValues) map[cursorPath]cursorOrder {
	first := cursorPath{at: r.entry}
	start := make(cursorOrder)
	for x := range a.names {
		if x.Class == ir.PPARAM && view(x.Type()) {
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
					if x, ok := nilOperand(cond).(*ir.Name); ok && x.Type() == types.ErrorType && a.names.Has(x) {
						failed := (cond.Op() == ir.ONE) == (i == 0)
						if state.sameError(path.err, x) && path.failed != failed {
							continue
						}
						dest.err, dest.failed = x, failed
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

func (a *cursorAnalysis) graph(fn *ir.Func, sites map[ir.Node]*flowPoint) *reachingValues {
	var flow *flowGraph
	var values valueFlow
	r := values.region(fn, sites, func(g *flowGraph) *flowPoint {
		flow = g
		for _, x := range fn.Dcl {
			if x.Curfn == fn && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) && !x.AutoTemp() && !x.Addrtaken() && !x.IsClosureVar() &&
				(x.Type() == types.Types[types.TINT] || x.Type().IsBoolean() || x.Type() == types.ErrorType || view(x.Type())) {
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
