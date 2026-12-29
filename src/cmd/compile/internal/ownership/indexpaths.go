// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"maps"
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A selector is evaluated before the enclosing store. Keep its identity
// even when several expressions at the same point use the same name.
type indexUse struct {
	site, index ir.Node
}

// A selection describes the subscript and the length against which it
// must be checked at this program point. Use the original coordinates
// even when storage will later be shared with other views.
type cellSelection func(ir.Node) (ir.Node, int64)

func arraySelection(n ir.Node) (ir.Node, int64) {
	if at, ok := n.(*ir.IndexExpr); ok && at.Op() == ir.OINDEX && at.X.Type().IsArray() {
		return at.Index, at.X.Type().NumElem()
	}
	return nil, 0
}

func (r *reachingValues) selectionRanges(events map[ir.Node]*flowPoint, selection cellSelection) map[ir.Node]indexInterval {
	uses := make(map[*flowPoint][]indexUse)
	for site, point := range events {
		if point != nil {
			index, _ := selection(site)
			uses[point] = append(uses[point], indexUse{site, index})
		}
	}
	return r.indexPaths(uses)
}

// hull covers both progressions. In addition to both internal strides,
// every common stride must divide the distance between the two origins.
func (r indexInterval) hull(s indexInterval) indexInterval {
	if s.lo < r.lo {
		r, s = s, r
	}
	return indexInterval{r.lo, max(r.hi, s.hi), gcd(gcd(r.step, s.step), s.lo-r.lo)}
}

// Restrict a progression to an inclusive interval without moving its
// origin to a different residue class. Both differences fit even if hi
// is MaxUint64. An empty intersection makes this edge infeasible.
func (r indexInterval) restrict(lo, hi uint64) (indexInterval, bool) {
	if lo > hi || r.hi < lo || r.lo > hi {
		return indexInterval{}, false
	}
	if r.lo < lo {
		r.lo = lo + (r.hi-lo)%r.step
		if r.lo > hi {
			return indexInterval{}, false
		}
	}
	if r.hi > hi {
		r.hi = hi - (hi-r.lo)%r.step
	}
	if r.lo == r.hi {
		r.step = 0
	}
	return r, true
}

func (r *reachingValues) indexLocal(x *ir.Name) bool {
	return x.Curfn == r.fn && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) &&
		!x.IsClosureVar() && !x.AutoTemp() && !x.Addrtaken() && !r.blocked[x] &&
		x.Type() != nil && x.Type().IsInteger()
}

func (r *reachingValues) indexTest(p *flowPoint) (*ir.Name, ir.Op, int64) {
	if cmp, ok := r.flow.predicate[p].(*ir.BinaryExpr); ok {
		v, op, lit := cmp.X, cmp.Op(), cmp.Y
		if ir.IsConst(v, constant.Int) {
			v, op, lit = lit, commuteComparison(op), v
		}
		if x, ok := v.(*ir.Name); ok && r.indexLocal(x) && ir.IsConst(lit, constant.Int) {
			if k, ok := constant.Int64Val(lit.Val()); ok && (k >= 0 || x.Type().IsSigned()) {
				return x, op, k
			}
		}
	}
	return nil, ir.OXXX, 0
}

// Keep bounds that cross zero separate from nonnegative progressions.
// No consumer of an indexInterval can mistake a negative operand for
// an array offset. A name occurs in at most one of the two maps.
type indexState struct {
	values indexIntervals
	signed map[*ir.Name]signedBounds
}

type signedBounds struct {
	lo, hi int64
}

func (b signedBounds) restrict(op ir.Op, k int64) (signedBounds, bool) {
	switch op {
	case ir.OLT:
		if k == math.MinInt64 {
			return b, false
		}
		b.hi = min(b.hi, k-1)
	case ir.OLE:
		b.hi = min(b.hi, k)
	case ir.OGT:
		if k == math.MaxInt64 {
			return b, false
		}
		b.lo = max(b.lo, k+1)
	case ir.OGE:
		b.lo = max(b.lo, k)
	case ir.OEQ:
		b.lo, b.hi = max(b.lo, k), min(b.hi, k)
	}
	return b, b.lo <= b.hi
}

func (in indexState) branch(x *ir.Name, op ir.Op, k int64, yes bool) (indexState, bool) {
	if !yes {
		switch op {
		case ir.OLT:
			op = ir.OGE
		case ir.OLE:
			op = ir.OGT
		case ir.OGT:
			op = ir.OLE
		case ir.OGE:
			op = ir.OLT
		case ir.ONE:
			op = ir.OEQ
		default:
			return in, true
		}
	}
	lo, hi := uint64(0), indexTypeMax(x.Type())
	b, known := in.values[x]
	if x.Type().IsSigned() && !known {
		window, ok := in.signed[x]
		if !ok {
			window = signedBounds{-int64(hi) - 1, int64(hi)}
		}
		window, ok = window.restrict(op, k)
		if !ok {
			return in, false
		}
		if window.lo < 0 {
			in.signed = maps.Clone(in.signed)
			if in.signed == nil {
				in.signed = make(map[*ir.Name]signedBounds)
			}
			in.signed[x] = window
			return in, true
		}
		if in.signed != nil {
			in.signed = maps.Clone(in.signed)
			delete(in.signed, x)
		}
		in.values = maps.Clone(in.values)
		in.values[x] = interval(uint64(window.lo), uint64(window.hi))
		return in, true
	}
	if k < 0 {
		// All remaining names are nonnegative.
		return in, op != ir.OLT && op != ir.OLE && op != ir.OEQ
	}
	if !known {
		b = interval(0, hi)
	}
	switch op {
	case ir.OLT:
		if k == 0 {
			return in, false
		}
		hi = uint64(k) - 1
	case ir.OLE:
		hi = uint64(k)
	case ir.OGT:
		lo = uint64(k) + 1
	case ir.OGE:
		lo = uint64(k)
	case ir.OEQ:
		lo, hi = uint64(k), uint64(k)
	default:
		return in, true
	}
	b, ok := b.restrict(lo, hi)
	if !ok {
		return in, false
	}
	in.values = maps.Clone(in.values)
	in.values[x] = b
	return in, true
}

// A stable operand reads the incoming state before any destination
// changes. An effectful expression may still bound its result on every
// normal return (for example, f() & 3). Infer that bound with no local
// facts. Never move or repeat the expression. An empty entry kills a fact.
type indexWrite struct {
	operand ir.Node
	result  *indexInterval
}

type indexWrites map[*ir.Name]indexWrite

func (r *reachingValues) indexWrites(stmt ir.Node) indexWrites {
	var writes indexWrites
	directWrites(stmt, func(x *ir.Name) {
		if !r.indexLocal(x) {
			return
		}
		if writes == nil {
			writes = make(indexWrites)
		}
		v := assignmentValue(stmt, x)
		if as, ok := stmt.(*ir.AssignOpStmt); ok {
			b := ir.NewBinaryExpr(as.Pos(), as.AsOp, x, as.Y)
			b.SetType(x.Type())
			v = b
		}
		var w indexWrite
		if v != nil && v.Type() != nil && types.Identical(x.Type(), v.Type()) {
			if stableOffset(v) {
				w.operand = v
			} else if b := indexIntervals(nil).interval(v); b.hi < indexTypeMax(x.Type()) {
				w.result = &b
			}
		}
		writes[x] = w
	})
	return writes
}

// Propagate only live inputs. Preserve the old state for other
// successors, for simultaneous assignments and for the join cache.
func (in indexState) advance(writes indexWrites, live ir.NameSet) indexState {
	if len(writes) == 0 && len(in.values) == len(live) && len(in.signed) == 0 {
		same := true
		for x := range in.values {
			if !live.Has(x) {
				same = false
				break
			}
		}
		if same {
			return in
		}
	}
	out := indexState{values: make(indexIntervals, len(live))}
	for x := range live {
		v, written := writes[x]
		if !written {
			if b, ok := in.values[x]; ok {
				out.values[x] = b
			} else if window, ok := in.signed[x]; ok {
				if out.signed == nil {
					out.signed = make(map[*ir.Name]signedBounds)
				}
				out.signed[x] = window
			}
		} else if v.result != nil {
			out.values[x] = *v.result
		} else if v.operand != nil {
			if b := in.evaluate(v.operand, nil); b.hi <= indexTypeMax(x.Type()) {
				out.values[x] = b
			}
		}
	}
	return out
}

// Trace operands back to their definitions. At a join, distinct values
// of dead names must not multiply the number of paths. Include the
// counters of loops crossed by a live value: the number of updates to
// an index can depend on a different induction variable.
func (r *reachingValues) indexInputs(uses map[*flowPoint][]indexUse, writes map[*flowPoint]indexWrites) map[*flowPoint]ir.NameSet {
	type input struct {
		p *flowPoint
		x *ir.Name
	}
	live := make(map[*flowPoint]ir.NameSet)
	var work []input
	read := func(p *flowPoint, v ir.Node) {
		ir.Visit(v, func(n ir.Node) {
			if x, ok := n.(*ir.Name); ok && r.indexLocal(x) {
				work = append(work, input{p, x})
			}
		})
	}
	for p, list := range uses {
		for _, u := range list {
			read(p, u.index)
		}
	}
	trace := func(data bool) {
		for len(work) > 0 {
			u := work[len(work)-1]
			work = work[:len(work)-1]
			names := live[u.p]
			if names.Has(u.x) {
				continue
			}
			names.Add(u.x)
			live[u.p] = names
			for _, p := range u.p.pred {
				w, written := writes[p][u.x]
				v := w.operand
				switch {
				case !written:
					work = append(work, input{p, u.x})
				case v != nil && data:
					read(p, v)
				case v != nil && ir.Any(v, func(n ir.Node) bool { return n == u.x }):
					work = append(work, input{p, u.x})
				}
			}
		}
	}
	trace(true)
	// For auxiliary counters carry their own updates without
	// pulling in the inputs of unrelated enclosing loops.
	for p := range live {
		if _, ok := r.flow.stmt[p].(*ir.ForStmt); ok {
			if x, _, _ := r.indexTest(p); x != nil {
				work = append(work, input{p, x})
			}
		}
	}
	trace(false)
	return live
}

// Keep paths separate until the use, so a tuple assignment or arithmetic
// expression sees values from the same predecessor. At a busy join
// propagate the full type domains once. This covers every remaining
// visit, without discarding proofs in unrelated parts of the function.
func (r *reachingValues) indexPaths(uses map[*flowPoint][]indexUse) map[ir.Node]indexInterval {
	return r.indexPathsFrom(uses, make(indexIntervals))
}

func (r *reachingValues) indexPathsFrom(uses map[*flowPoint][]indexUse, entry indexIntervals) map[ir.Node]indexInterval {
	if len(uses) == 0 {
		return nil
	}
	type path struct {
		at    *flowPoint
		facts indexState
	}
	writes := make(map[*flowPoint]indexWrites)
	for p, stmt := range r.flow.stmt {
		if w := r.indexWrites(stmt); len(w) != 0 {
			writes[p] = w
		}
	}
	live := r.indexInputs(uses, writes)
	out := make(map[ir.Node]indexInterval)
	seen := make(map[*flowPoint][]indexState)
	work := []path{{r.entry, indexState{values: entry}}}
	for len(work) > 0 {
		in := work[len(work)-1]
		work = work[:len(work)-1]
		p := in.at
		if p == r.entry || len(p.pred) > 1 {
			const maxPaths = 128
			paths := seen[p]
			if len(paths) > maxPaths || knownIndexPath(paths, in.facts) {
				continue
			}
			if len(paths) == maxPaths {
				in.facts = indexState{values: make(indexIntervals)}
			}
			seen[p] = append(paths, in.facts)
		}
		for _, use := range uses[p] {
			b := in.facts.evaluate(use.index, nil)
			if prev, ok := out[use.site]; ok {
				b = prev.hull(b)
			}
			out[use.site] = b
		}
		next := r.flow.next[p]
		x, op, k := r.indexTest(p)
		for i, q := range next {
			state := in.facts.advance(writes[p], live[q])
			if x != nil && live[q].Has(x) && len(next) == 2 && next[0] != next[1] {
				var ok bool
				state, ok = state.branch(x, op, k, i == 0)
				if !ok {
					continue
				}
			}
			work = append(work, path{q, state})
		}
	}
	return out
}

func knownIndexPath(paths []indexState, facts indexState) bool {
	for _, old := range paths {
		// A loop can revisit a state with a strictly smaller interval
		// on every trip. The earlier, wider state already covers all
		// of these paths. Check stride and alignment as well as bounds.
		if maps.Equal(old.signed, facts.signed) && maps.EqualFunc(old.values, facts.values, func(a, b indexInterval) bool {
			return a.hull(b) == a
		}) {
			return true
		}
	}
	return false
}
