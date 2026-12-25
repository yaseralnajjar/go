// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Slice and string names stand for current lengths and nil stands for zero.
// All sums are mathematical. Only a proved bound authorizes using
// the corresponding machine operation without an overflow check.
type cursorRelation struct {
	lo, hi, width, offset *ir.Name
	kind                  cursorKind
	floor                 int64
}

type cursorKind uint8

const (
	// With no width, lo <= hi. Otherwise lo + width <= hi.
	// A true map value strengthens the first to a strict order
	// and the second to an exact measurement.
	cursorBound cursorKind = iota
	cursorLimit            // hi - lo <= width, strict when the map value is true
	cursorAhead            // width <= hi + 1 in mathematical integers
	cursorFloor            // floor <= width, from an integer comparison
	cursorNil              // width is a nil error on every reaching path
	cursorIndex            // lo + offset + width < hi, width is a signed result
)

type cursorOrder map[cursorRelation]bool

// Preserve order across a join only when it holds on every incoming
// edge. In particular a strict inequality may become non-strict.
func (o cursorOrder) meet(in cursorOrder) bool {
	changed := false
	for pair, strict := range o {
		if other, ok := in[pair]; !ok {
			// A cursor that did not advance satisfies the same one-step
			// bound as one that did. Preserve it in either join order.
			if pair.kind == cursorAhead && in.holds(pair.width, pair.hi, false) {
				continue
			}
			if pair.width == nil && pair.lo != nil && pair.hi != nil {
				ahead := cursorRelation{kind: cursorAhead, width: pair.lo, hi: pair.hi}
				if _, ok := in[ahead]; ok {
					o[ahead] = false
				}
			}
			delete(o, pair)
			changed = true
		} else if strict && !other {
			o[pair] = false
			changed = true
		}
	}
	return changed
}

func (o cursorOrder) forget(x *ir.Name) {
	for pair := range o {
		if x == pair.lo || x == pair.hi || x == pair.width || x == pair.offset {
			delete(o, pair)
		}
	}
}

func (o cursorOrder) holds(x, y *ir.Name, strict bool) bool {
	if x == y {
		return !strict
	}
	lt, ok := o[cursorRelation{lo: x, hi: y}]
	return ok && (!strict || lt)
}

// Keep the transitive closure so overwriting an intermediate value
// does not destroy a relation between two unchanged endpoints.
func (o cursorOrder) add(x, y *ir.Name, strict bool) {
	if x == y || o.holds(x, y, strict) {
		return
	}
	type bound struct {
		x      *ir.Name
		strict bool
	}
	before, after := []bound{{x, false}}, []bound{{y, false}}
	for pair, lt := range o {
		if pair.width != nil {
			continue
		}
		if pair.hi == x {
			before = append(before, bound{pair.lo, lt})
		}
		if pair.lo == y {
			after = append(after, bound{pair.hi, lt})
		}
	}
	for _, a := range before {
		for _, b := range after {
			if a.x != b.x {
				pair := cursorRelation{lo: a.x, hi: b.x}
				o[pair] = o[pair] || strict || a.strict || b.strict
			}
		}
	}
}

func (o cursorOrder) equal(x, y *ir.Name) {
	o.add(x, y, false)
	o.add(y, x, false)
}

// Error names form a separate equivalence relation. A copy may be
// tested after the source has been overwritten or on a later loop
// iteration. Reuse the same kill, join and liveness rules as for
// integer endpoints, without connecting an error to numeric zero.
func (o cursorOrder) sameError(x, y *ir.Name) bool {
	return x != nil && o.holds(x, y, false) && o.holds(y, x, false)
}

type cursorAnalysis struct {
	names  ir.NameSet
	tested ir.NameSet // slice headers compared with nil
	live   map[*flowPoint]ir.NameSet
	widths map[*ir.AssignListStmt]cursorWidth
	starts []cursorRelation // computed lower bounds on slice expressions
}

func cursorHeaderType(t *types.Type) bool { return view(t) || t.IsString() }

func (a *cursorAnalysis) operand(n ir.Node) (*ir.Name, bool) {
	if n == nil || len(n.Init()) != 0 || n.Type() != types.Types[types.TINT] {
		return nil, false
	}
	if integerLiteral(n, 0) {
		return nil, true
	}
	if l, ok := n.(*ir.UnaryExpr); ok && l.Op() == ir.OLEN {
		x, ok := l.X.(*ir.Name)
		return x, ok && a.names.Has(x) && cursorHeaderType(x.Type())
	}
	x, ok := n.(*ir.Name)
	return x, ok && a.names.Has(x)
}

// A selected edge can establish or strengthen a bound. Only plain
// operands are admissible. In particular no condition can update the
// cursor between the two reads.
func (a *cursorAnalysis) assume(o cursorOrder, test *ir.BinaryExpr, yes bool) bool {
	if len(test.Init()) != 0 || test.RType != nil {
		return true
	}
	// Track explicit lower bounds separately from the order on names.
	// Store only constants present in the program so the domain stays
	// finite even for loop-carried counters.
	if v, cmp, k := limitOperands(test); k > 0 && len(test.X.Init()) == 0 && len(test.Y.Init()) == 0 {
		if x, ok := a.operand(v); ok && x != nil {
			if (yes && (cmp == ir.OGE || cmp == ir.OGT || cmp == ir.OEQ)) ||
				(!yes && (cmp == ir.OLT || cmp == ir.OLE || cmp == ir.ONE)) {
				if k < math.MaxInt64 && (yes && cmp == ir.OGT || !yes && cmp == ir.OLE) {
					k++
				}
				o.add(nil, x, true)
				o[cursorRelation{kind: cursorFloor, width: x, floor: k}] = false
			}
		}
	}
	op := test.Op()
	left, right := test.X, test.Y
	// Subtracting nonnegative endpoints cannot wrap. A comparison
	// with zero is then a direct comparison of the endpoints.
	if sub, ok := left.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && sub.RType == nil &&
		len(sub.Init()) == 0 && sub.Type() == types.Types[types.TINT] {
		hi, hok := a.operand(sub.X)
		lo, lok := a.operand(sub.Y)
		if hok && lok && o.holds(nil, hi, false) && o.holds(nil, lo, false) {
			if integerLiteral(right, 0) {
				left, right = sub.X, sub.Y
			} else if width, ok := a.operand(right); ok && width != nil && o.holds(lo, hi, false) {
				o.compareDistance(lo, hi, width, op, yes)
				return true
			}
		}
	}
	x, ok := a.operand(left)
	if !ok {
		return true
	}
	y, ok := a.operand(right)
	if !ok {
		return true
	}
	if op == ir.OGE || op == ir.OGT {
		x, y = y, x
		op = commuteComparison(op)
	}
	switch op {
	case ir.OLE, ir.OLT:
		strict := op == ir.OLT
		if !yes {
			x, y = y, x
			strict = !strict
		}
		if o.holds(y, x, !strict) {
			return false
		}
		o.add(x, y, strict)
		o.closeDistances()
		// If x is no greater than an available width, the
		// resulting window fits even after that width dies.
		if x != nil && y != nil && x != y {
			for span := range o {
				if span.kind == cursorBound && span.width == y {
					o.fit(span.lo, span.hi, x)
				}
			}
		}
	case ir.OEQ, ir.ONE:
		if yes == (op == ir.OEQ) {
			if o.holds(x, y, true) || o.holds(y, x, true) {
				return false
			}
			o.equal(x, y)
			o.closeDistances()
		} else if o.holds(x, y, false) {
			if o.holds(y, x, false) {
				return false
			}
			o.add(x, y, true)
		} else if o.holds(y, x, false) {
			o.add(y, x, true)
		}
	}
	return true
}

// A zero origin turns an upper bound on a distance into one on
// the endpoint. An exact zero width makes the endpoints equal.
// Either rule can enable the other, so close the order before using
// it to infer new widths. The result must not depend on map order.
func (o cursorOrder) closeDistances() {
	for changed := true; changed; {
		changed = false
		for span, strong := range o {
			if span.width == nil || span.kind != cursorLimit && span.kind != cursorBound {
				continue
			}
			var end *ir.Name
			var strict bool
			switch {
			case span.kind == cursorLimit && o.holds(span.lo, nil, false):
				end, strict = span.width, strong
			case span.kind != cursorLimit && strong && o.holds(span.width, nil, false):
				end = span.lo
			default:
				continue
			}
			if span.hi != end && !o.holds(span.hi, end, strict) {
				o.add(span.hi, end, strict)
				changed = true
			}
		}
	}
}

// compareDistance records a bound on hi-lo. On the lower-bound
// edge width bytes fit at lo. On the other edge a subsequent slide
// to the beginning of the buffer has a known upper bound.
func (o cursorOrder) compareDistance(lo, hi, width *ir.Name, op ir.Op, yes bool) {
	var strict bool
	switch op {
	case ir.OLT, ir.OLE:
		strict = op == ir.OLT
	case ir.OGT, ir.OGE:
		yes = !yes
		strict = op == ir.OGE
	default:
		return
	}
	if !yes {
		// The caller proved that lo is nonnegative.
		o.add(width, hi, false)
		o.fit(lo, hi, width)
		return
	}
	key := cursorRelation{lo: lo, hi: hi, width: width, kind: cursorLimit}
	o[key] = o[key] || strict
	if o.holds(lo, nil, false) {
		o.add(hi, width, o[key])
	}
}

// fit records lo+width <= hi, including the bounds that survive
// when hi is dead at the next statement. Keep any known equalities.
func (o cursorOrder) fit(lo, hi, width *ir.Name) {
	record := func(end *ir.Name) {
		key := cursorRelation{lo: lo, hi: end, width: width}
		if _, ok := o[key]; !ok {
			o[key] = false
		}
	}
	record(hi)
	for p := range o {
		if p.width == nil && p.lo == hi {
			record(p.hi)
		}
	}
}

// A checked sum can become a new endpoint without changing either
// operand. A bound on the mathematical sum also excludes overflow.
func (a *cursorAnalysis) sum(o cursorOrder, dst *ir.Name, add *ir.BinaryExpr) bool {
	if add.Op() != ir.OADD || add.Type() != types.Types[types.TINT] || len(add.Init()) != 0 || add.RType != nil {
		return false
	}
	lo, lok := a.operand(add.X)
	width, wok := a.operand(add.Y)
	if !lok || !wok || width == nil || dst == lo || dst == width || !o.holds(nil, lo, false) || !o.holds(nil, width, false) {
		return false
	}
	o.forget(dst)
	for span := range o {
		if span.kind == cursorBound && span.lo == lo && span.width == width {
			o.add(lo, dst, o.holds(nil, width, true))
			o.add(width, dst, o.holds(nil, lo, true))
			o.add(dst, span.hi, false)
		}
	}
	return true
}

func (a *cursorAnalysis) window(n ir.Node) (lo, hi *ir.Name, ok bool) {
	if n == nil || len(n.Init()) != 0 || !cursorHeaderType(n.Type()) {
		return
	}
	if x, isName := n.(*ir.Name); isName {
		return nil, x, a.names.Has(x)
	}
	s, isSlice := n.(*ir.SliceExpr)
	if !isSlice || s.Op() != ir.OSLICE && s.Op() != ir.OSLICESTR || s.Max != nil {
		return
	}
	header, isName := s.X.(*ir.Name)
	if !isName || !a.names.Has(header) {
		return
	}
	if s.Low != nil {
		lo, ok = a.operand(s.Low)
		if !ok {
			return
		}
	}
	if s.High == nil {
		return lo, header, true
	}
	hi, ok = a.operand(s.High)
	return
}

// Record the width of a checked interval. The operand order proves
// that subtraction fits in int. Read both operands before killing the
// destination, since either one can be overwritten by the assignment.
func (a *cursorAnalysis) difference(o cursorOrder, dst *ir.Name, sub *ir.BinaryExpr) bool {
	if sub.Op() != ir.OSUB || sub.Type() != types.Types[types.TINT] || len(sub.Init()) != 0 || sub.RType != nil {
		return false
	}
	lo, ok := a.operand(sub.Y)
	if !ok || !o.holds(nil, lo, false) {
		return false
	}
	hi, ok := a.operand(sub.X)
	if !ok || !o.holds(lo, hi, false) || lo == dst || hi == dst {
		return false
	}
	o.forget(dst)
	o.add(nil, dst, o.holds(lo, hi, true))
	o.add(dst, hi, false)
	if o.holds(hi, lo, false) {
		o.equal(dst, nil)
	}
	o.fit(lo, hi, dst)
	o[cursorRelation{lo: lo, hi: hi, width: dst}] = true
	return true
}

// measure records a count bounded by a window and reports whether
// that window is nonempty. Preserve any upper bounds that survive
// when the original high endpoint dies at this statement.
func (o cursorOrder) measure(x, lo, hi *ir.Name) bool {
	if lo == x || hi == x || !o.holds(nil, lo, false) || !o.holds(lo, hi, false) {
		return false
	}
	o.add(x, hi, false)
	o.fit(lo, hi, x)
	return o.holds(lo, hi, true)
}

// In i += copy(buf[i:end], src), the measured width never exceeds
// end-i. Prove the interval first so the addition cannot overflow.
// The same bound applies when the window is the source of the copy.
func (a *cursorAnalysis) advanceCopy(o cursorOrder, dst *ir.Name, rhs ir.Node) bool {
	cp, ok := rhs.(*ir.BinaryExpr)
	if !ok || cp.Op() != ir.OCOPY || len(cp.Init()) != 0 || !o.holds(nil, dst, false) {
		return false
	}
	for _, arg := range []ir.Node{cp.X, cp.Y} {
		lo, hi, ok := a.window(arg)
		if ok && lo == dst && hi != dst && o.holds(lo, hi, false) {
			o.forget(dst)
			o.add(nil, dst, false)
			o.add(dst, hi, false)
			return true
		}
	}
	return false
}

// Check the pre-state before killing the old cursor. Retain lower
// bounds on an increasing cursor only after proving that the sum
// fits in int. The upper endpoint is itself an int or a slice length.
func (o cursorOrder) advance(x, width *ir.Name, one bool) bool {
	var upper []*ir.Name
	if one {
		for p, strict := range o {
			if p.lo == x && p.width == nil && strict {
				upper = append(upper, p.hi)
			}
		}
	} else if width != nil && o.holds(nil, width, false) {
		if o.holds(x, nil, false) && o.holds(nil, x, false) {
			upper = append(upper, width)
		}
		for p := range o {
			if p.kind == cursorBound && p.lo == x && p.width == width {
				upper = append(upper, p.hi)
			}
		}
	}
	if len(upper) == 0 {
		return false
	}
	positive := one || o.holds(nil, width, true)
	old := maps.Clone(o)
	o.forget(x)
	for p, lt := range old {
		if p.hi == x && p.width == nil {
			o.add(p.lo, x, positive || lt)
		}
		// In a compaction loop, the output position may advance
		// before the input position. No machine addition is implied
		// by this fact. Consume it only on a proven non-wrapping step.
		if one && p.width == nil && p.lo == x && !lt && p.hi != nil && p.hi.Type() == types.Types[types.TINT] {
			o[cursorRelation{kind: cursorAhead, width: x, hi: p.hi}] = false
		}
		if positive && p.kind == cursorAhead && p.hi == x {
			o.add(p.width, x, false)
		}
	}
	for _, hi := range upper {
		if hi != x {
			o.add(x, hi, false)
		}
	}
	return true
}
