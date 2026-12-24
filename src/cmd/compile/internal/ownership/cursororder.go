// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A cursor relation is lo <= hi or, for a width returned by a copy
// or a checked call, lo + width <= hi. Slice names stand for their
// current lengths and nil stands for zero. For an order, a true map
// value means strict inequality. For a width, it means that the sum
// equals hi. Both refinements require agreement on all incoming paths.
// Addition is mathematical, never machine arithmetic.
type cursorRelation struct {
	lo, hi, width *ir.Name
}
type cursorOrder map[cursorRelation]bool

// Preserve order across a join only when it holds on every incoming
// edge. In particular a strict inequality may become non-strict.
func (o cursorOrder) meet(in cursorOrder) bool {
	changed := false
	for pair, strict := range o {
		if other, ok := in[pair]; !ok {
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
		if x == pair.lo || x == pair.hi || x == pair.width {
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
	names ir.NameSet
	live  map[*flowPoint]ir.NameSet
}

func (a *cursorAnalysis) operand(n ir.Node) (*ir.Name, bool) {
	if n == nil || len(n.Init()) != 0 || n.Type() != types.Types[types.TINT] {
		return nil, false
	}
	if integerLiteral(n, 0) {
		return nil, true
	}
	if l, ok := n.(*ir.UnaryExpr); ok && l.Op() == ir.OLEN {
		x, ok := l.X.(*ir.Name)
		return x, ok && a.names.Has(x) && view(x.Type())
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
	op := test.Op()
	left, right := test.X, test.Y
	// Compare an interval with zero without manufacturing a temporary.
	// Both endpoints must be nonnegative so subtraction cannot wrap.
	if sub, ok := left.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && sub.RType == nil &&
		len(sub.Init()) == 0 && sub.Type() == types.Types[types.TINT] && integerLiteral(right, 0) {
		x, xok := a.operand(sub.X)
		y, yok := a.operand(sub.Y)
		if xok && yok && o.holds(nil, x, false) && o.holds(nil, y, false) {
			left, right = sub.X, sub.Y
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
	case ir.OEQ, ir.ONE:
		if yes == (op == ir.OEQ) {
			if o.holds(x, y, true) || o.holds(y, x, true) {
				return false
			}
			o.equal(x, y)
			// An empty measured span has coincident endpoints. The
			// upper bound from a short read alone cannot prove this.
			for span, exact := range o {
				if exact && span.width != nil && o.holds(span.width, nil, false) {
					o.add(span.hi, span.lo, false)
				}
			}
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

func (a *cursorAnalysis) window(n ir.Node) (lo, hi *ir.Name, ok bool) {
	if n == nil || len(n.Init()) != 0 || !view(n.Type()) {
		return
	}
	if x, isName := n.(*ir.Name); isName {
		return nil, x, a.names.Has(x)
	}
	s, isSlice := n.(*ir.SliceExpr)
	if !isSlice || s.Op() != ir.OSLICE || s.Max != nil {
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
	o[cursorRelation{lo, hi, dst}] = true
	return true
}

// The count of a successful copy is positive exactly when both
// operands are nonempty. A call summary alone gives no such guarantee.
func (a *cursorAnalysis) measure(o cursorOrder, x *ir.Name, args ...ir.Node) {
	positive := len(args) == 2
	for _, arg := range args {
		lo, hi, ok := a.window(arg)
		if !ok || lo == x || hi == x || !o.holds(nil, lo, false) || !o.holds(lo, hi, false) {
			positive = false
			continue
		}
		positive = positive && o.holds(lo, hi, true)
		o.add(x, hi, false)
		// The original high endpoint can die at this copy. Keep
		// bounds such as lo + x <= len(buf) for a later advance
		// even when the intervening high cursor is no longer live.
		o[cursorRelation{lo, hi, x}] = false
		for pair := range o {
			if pair.width == nil && pair.lo == hi {
				o[cursorRelation{lo, pair.hi, x}] = false
			}
		}
	}
	o.add(nil, x, positive)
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
			if p.lo == x && p.width == width {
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
	}
	for _, hi := range upper {
		if hi != x {
			o.add(x, hi, false)
		}
	}
	return true
}
