// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func intSum(n ir.Node) (*ir.BinaryExpr, bool) {
	b, ok := n.(*ir.BinaryExpr)
	return b, ok && b.Op() == ir.OADD && b.Type() == types.Types[types.TINT] && len(b.Init()) == 0 && b.RType == nil
}

// reverseEnd proves that a reversed index is in [0, end). The
// condition 0 <= i < end also proves that each intermediate result
// in end-1-i, end-i-1 or end-(i+1) is representable as an int.
func (a *cursorAnalysis) reverseEnd(o cursorOrder, index ir.Node) *ir.Name {
	sub, ok := index.(*ir.BinaryExpr)
	if !ok || sub.Op() != ir.OSUB || sub.Type() != types.Types[types.TINT] || len(sub.Init()) != 0 || sub.RType != nil {
		return nil
	}
	end, i := sub.X, sub.Y
	if b, ok := end.(*ir.BinaryExpr); ok && b.Op() == ir.OSUB && len(b.Init()) == 0 && b.RType == nil && b.Type() == sub.Type() {
		end = b.X
		if integerLiteral(b.Y, 1) {
			i = sub.Y
		} else if integerLiteral(sub.Y, 1) {
			i = b.Y
		} else {
			return nil
		}
	} else if b, ok := intSum(i); ok && integerLiteral(b.Y, 1) {
		i = b.X
	} else {
		return nil
	}
	hi, known := a.operand(end)
	pos, valid := a.operand(i)
	if !known || !valid || !o.holds(nil, pos, false) || !o.holds(pos, hi, true) {
		return nil
	}
	return hi
}

// For data[base+skip:end], require the addition itself to fit.
// A comparison of the wrapped sum with end would not suffice.
func (a *cursorAnalysis) computedStart(s *ir.SliceExpr) (cursorRelation, bool) {
	if s.Op() != ir.OSLICE || len(s.Init()) != 0 || s.Max != nil {
		return cursorRelation{}, false
	}
	buf, ok := s.X.(*ir.Name)
	add, sum := intSum(s.Low)
	if !ok || !a.names.Has(buf) || !view(buf.Type()) || !sum {
		return cursorRelation{}, false
	}
	base, bok := a.operand(add.X)
	skip, sok := a.operand(add.Y)
	end := buf
	if s.High != nil {
		end, ok = a.operand(s.High)
	}
	return cursorRelation{lo: base, width: skip, hi: end}, ok && bok && sok && skip != nil
}

func (o cursorOrder) fitsStart(s cursorRelation) bool {
	if !o.holds(nil, s.lo, false) || !o.holds(nil, s.width, false) {
		return false
	}
	_, fit := o[s]
	return fit || o.holds(s.lo, nil, false) && o.holds(s.width, s.hi, false) ||
		o.holds(s.width, nil, false) && o.holds(s.lo, s.hi, false)
}

// Either term may be zero on entry to a loop. After a slide the
// other may be zero instead. Keep the common consequence at the join.
func (a *cursorAnalysis) joinStarts(o cursorOrder) {
	for _, s := range a.starts {
		if _, known := o[s]; !known && o.fitsStart(s) {
			o[s] = false
		}
	}
}

// A strict result summary bounds the index relative to the actual
// input window. It does not imply success. A separate sign test must
// precede use of the index as a position.
func (a *cursorAnalysis) indexValue(o cursorOrder, dst *ir.Name, n ir.Node) {
	if b, ok := n.(*ir.BinaryExpr); ok && b.Op() == ir.OSUB && len(b.Init()) == 0 && b.RType == nil && b.Type() == types.Types[types.TINT] && bound(b.Y, -1) > 0 {
		if x, ok := a.operand(b.X); ok && x != dst && o.holds(nil, x, false) {
			o.add(dst, x, true)
			if o.covers(x, bound(b.Y, -1)) {
				o.add(nil, dst, false)
			}
		}
		return
	}
	if add, ok := intSum(n); ok && integerLiteral(add.Y, 1) {
		if sum, ok := intSum(add.X); ok {
			base, bok := a.operand(sum.X)
			index, iok := a.operand(sum.Y)
			if bok && iok && base != dst && index != dst {
				o.endIndex(dst, base, index)
			}
		} else if index, ok := a.operand(add.X); ok && index != dst {
			o.endIndex(dst, nil, index)
		}
		return
	}
	call, ok := n.(*ir.CallExpr)
	if !ok || typecheck.Target == nil {
		return
	}
	arg, b := lengthArgument(call, typecheck.Target, 0)
	if b == nil || !b.Strict || arg == nil {
		return
	}
	lo, hi, plain := a.window(arg)
	var offset *ir.Name
	if !plain {
		s, ok := arg.(*ir.SliceExpr)
		if !ok {
			return
		}
		start, ok := a.computedStart(s)
		if !ok || !o.fitsStart(start) {
			return
		}
		lo, offset, hi = start.lo, start.width, start.hi
	}
	if dst == lo || dst == offset || dst == hi || !o.holds(nil, lo, false) || !o.holds(lo, hi, false) {
		return
	}
	// Preserve any surviving upper bounds when the high endpoint dies.
	record := func(end *ir.Name) {
		o[cursorRelation{lo: lo, hi: end, width: dst, offset: offset, kind: cursorIndex}] = false
	}
	record(hi)
	for p := range o {
		if p.width == nil && p.lo == hi {
			record(p.hi)
		}
	}
	if b.Nonnegative {
		o.add(nil, dst, false)
	}
	o.add(dst, hi, true)
}

// Consume the offset of a relative index, or advance the base past
// the element. Check all operands in the pre-state before forgetting
// the previous destination.
func (a *cursorAnalysis) advanceIndex(o cursorOrder, dst *ir.Name, rhs ir.Node) bool {
	if add, ok := intSum(rhs); ok && integerLiteral(add.Y, 1) {
		i, ok := a.operand(add.X)
		return ok && o.endIndex(dst, dst, i)
	}
	skip, ok := a.operand(rhs)
	if !ok || skip == nil || !o.holds(nil, skip, false) || !o.holds(nil, dst, false) {
		return false
	}
	var keep []cursorRelation
	for p := range o {
		if p.kind == cursorIndex && p.width == dst && p.offset == skip && p.lo != dst && p.hi != dst {
			p.offset = nil
			keep = append(keep, p)
		}
	}
	if len(keep) == 0 {
		return false
	}
	o.forget(dst)
	o.add(nil, dst, false)
	for _, p := range keep {
		o[p] = false
		o.add(dst, p.hi, true)
	}
	return true
}

// A strict bound on base+index also proves the exclusive end
// base+index+1 representable, including when end is MaxInt.
func (o cursorOrder) endIndex(dst, base, index *ir.Name) bool {
	if index == nil || !o.holds(nil, base, false) || !o.holds(nil, index, false) {
		return false
	}
	var ends []*ir.Name
	for p := range o {
		if p.kind == cursorIndex && p.lo == base && p.offset == nil && p.width == index && p.hi != dst {
			ends = append(ends, p.hi)
		}
	}
	if len(ends) == 0 {
		return false
	}
	o.forget(dst)
	o.add(nil, dst, true)
	if base != dst {
		o.add(base, dst, true)
	}
	if index != dst {
		o.add(index, dst, true)
	}
	for _, end := range ends {
		o.add(dst, end, false)
	}
	return true
}
