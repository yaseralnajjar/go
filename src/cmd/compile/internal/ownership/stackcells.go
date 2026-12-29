// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A fixed field may be disjoint from another field even when the
// two indices might select the same record. Keep the possible byte
// ranges in ascending order, one per element. A fixed address has
// just one range. The zero value carries no proof.
type stackCells struct {
	first, end, stride, width uint8
}

func (c *checker) argumentCells(a argument) stackCells {
	if a.viaRelay || a.root == nil || a.root.Class != ir.PAUTO || a.root.Curfn != c.fn ||
		!smallAggregate(a.root.Type()) || a.at == nil || !a.at.Type().IsPtr() {
		return stackCells{}
	}
	slot := joinedSlot(stackPointerOperand(a.at))
	if slot.Root == nil {
		slot = derivedPointer(c.fn, a.at, c.localBorrows).OwnershipSlotBorrow
	}
	if slot.Root != a.root {
		return stackCells{}
	}
	cells := slotCells(slot, a.at.Type().Elem().Size())
	if slot.Site != nil && slot.Site.Index == slot.Index {
		return cells.restrict(c.arrayIndices.selection(slot.Site))
	}
	return cells
}

// Narrow only the argument footprint. The independent bounds check
// still applies to each access. Widen the arithmetic before applying
// the stride and keep the full footprint if the range does not fit.
func (s stackCells) restrict(span indexInterval) stackCells {
	if span.lo > span.hi || span.hi >= 128 {
		return s
	}
	end := int(s.first) + int(span.hi)*int(s.stride) + int(s.width)
	if end > int(s.end) {
		return s
	}
	s.first += uint8(span.lo) * s.stride
	s.end = uint8(end)
	// With two or more possible starts the distance between
	// adjacent starts is smaller than the size of the slot.
	if span.step > 1 && span.step <= span.hi-span.lo {
		s.stride *= uint8(span.step)
	}
	return s
}

func slotCells(slot ir.OwnershipSlotBorrow, width int64) stackCells {
	lo, hi := slot.Lo, slot.Hi
	if slot.Root == nil || lo < 0 || hi <= lo || hi > slot.Root.Type().Size() || hi > 128 || width <= 0 {
		return stackCells{}
	}
	stride, offset := slot.Stride, slot.Offset
	if slot.Index == nil {
		if hi-lo != width || stride != 0 || offset != 0 {
			return stackCells{}
		}
		stride = width
	}
	if stride <= 0 || (hi-lo)%stride != 0 || offset < 0 || offset > stride-width {
		return stackCells{}
	}
	return stackCells{uint8(lo + offset), uint8(hi), uint8(stride), uint8(width)}
}

// Compare two sets of half-open intervals. Advance only past ranges
// that end before the other range starts. A small aggregate has at
// most 128 bytes, so a start plus one stride fits in a byte.
func (a stackCells) disjoint(b stackCells) bool {
	if a.stride == 0 || b.stride == 0 {
		return false
	}
	for i, j := a.first, b.first; i < a.end && j < b.end; {
		switch {
		case i+a.width <= j:
			i += a.stride
		case j+b.width <= i:
			j += b.stride
		default:
			return false
		}
	}
	return true
}
