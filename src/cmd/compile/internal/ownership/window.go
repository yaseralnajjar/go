// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"slices"
)

// A range key lies strictly below the original length. If the current
// header cannot shrink, both i and i+1 are legal slice endpoints. Even
// when the length is MaxInt the addition cannot overflow.
type rangeEnd struct {
	key  *ir.Name
	next bool
}

// A guard supplies the remaining inequality len(width) <= end. Its
// lifetime is the taken edge of the comparison.
type windowBound struct {
	end   rangeEnd
	width *ir.Name
}

func (c *checker) rangeEnd(n ir.Node) rangeEnd {
	if n == nil || len(n.Init()) != 0 || n.Type() != types.Types[types.TINT] {
		return rangeEnd{}
	}
	var end rangeEnd
	if add, ok := n.(*ir.BinaryExpr); ok && add.Op() == ir.OADD && bound(add.Y, -1) == 1 && len(add.Y.Init()) == 0 {
		end.next = true
		n = add.X
	}
	key, ok := n.(*ir.Name)
	if !ok || c.rangeBounds[key] == nil {
		return rangeEnd{}
	}
	end.key = key
	return end
}

func (c *checker) windowStart(n ir.Node, base *ir.Name, end rangeEnd) bool {
	if end.key == nil || c.rangeBounds[end.key] != base {
		return false
	}
	sub, ok := n.(*ir.BinaryExpr)
	if !ok || sub.Op() != ir.OSUB || len(n.Init()) != 0 || c.rangeEnd(sub.X) != end {
		return false
	}
	w := c.stableHeader(sub.Y)
	return w != nil && slices.Contains(c.windows, windowBound{end, w})
}

// A comparison establishes low <= high or low <= len(header). Keep
// the inclusive relation separate from strict bounds for indexing.
type sliceLimit struct {
	low, high, header *ir.Name
}

// A dynamic slice needs all three inequalities on the same path:
// 0 <= low <= high <= len(base). A fresh range variable supplies
// both outer bounds when iterating over the same header.
func (c *checker) boundedInterval(n *ir.SliceExpr, base *ir.Name) bool {
	if len(c.limits) == 0 {
		return false
	}
	lo, _ := n.Low.(*ir.Name)
	hi, _ := n.High.(*ir.Name)
	if n.Low != nil && lo == nil || n.High != nil && hi == nil {
		return false
	}
	// For a split guarded by 0 <= i <= j <= len(s), apply the
	// same proof to s[:i:i] and s[j:] as to the middle s[i:j:j].
	first, last := lo, hi
	if first == nil {
		first = hi
	}
	if last == nil {
		last = lo
	}
	if first == nil || lo != nil && hi != nil && lo != hi && !slices.Contains(c.limits, sliceLimit{low: lo, high: hi}) {
		return false
	}
	nonnegative := func(x *ir.Name) bool { return c.rangeBounds[x] != nil || slices.Contains(c.indices, indexFact{x, nil}) }
	fits := func(x *ir.Name) bool {
		return c.rangeBounds[x] == base || slices.Contains(c.limits, sliceLimit{low: x, header: base})
	}
	lower, upper := nonnegative(first), fits(last)
	for _, order := range c.limits {
		if lower && upper {
			break
		}
		if order.high == first && nonnegative(order.low) {
			lower = true
		}
		if order.low == last && order.high != nil && fits(order.high) {
			upper = true
		}
	}
	return lower && upper
}

// Recognize s[end-len(t):end] and slices with a single endpoint.
// A guarded length or its distance from the end of the base can
// bound either a prefix or a suffix. No minimum result length follows.
func (c *checker) boundedWindow(n *ir.SliceExpr, base *ir.Name) bool {
	// A full slice with the same stable high and maximum needs
	// exactly the proof for the corresponding two-index slice.
	if n.Max != nil && (n.Max != n.High || c.stableIndex(n.Max) == nil) {
		return false
	}
	if c.boundedInterval(n, base) {
		return true
	}
	if n.Low != nil && n.High != nil {
		return c.windowStart(n.Low, base, c.rangeEnd(n.High))
	}
	endpoint := n.Low
	if endpoint == nil {
		endpoint = n.High
	}
	if c.dividedLength(endpoint, base) {
		return true
	}
	// A minimum fits if one operand fits and none can be negative.
	// Check the original header even for a saved endpoint: a later
	// reassignment can make a previously valid length too large.
	if m, ok := c.boundExpr(endpoint, ir.OMIN).(*ir.CallExpr); ok && m.Op() == ir.OMIN && len(m.Init()) == 0 {
		fits := false
		for _, arg := range m.Args {
			if c.stableHeader(arg) == base || c.dividedLength(arg, base) {
				fits = true
			} else if countLimit(arg) < 0 {
				return false
			}
		}
		return fits
	}
	if end := c.rangeEnd(endpoint); end.key != nil && c.rangeBounds[end.key] == base {
		return true
	}
	if sub, ok := endpoint.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && len(sub.Init()) == 0 && c.stableHeader(sub.X) == base {
		endpoint = sub.Y
	}
	if c.reverseIndex(endpoint, base) {
		return true
	}
	w := c.stableHeader(endpoint)
	return w != nil && c.covers(w, base, 1)
}

// Dividing a nonnegative length by a positive constant gives
// another valid endpoint, including for an empty input.
func (c *checker) dividedLength(v ir.Node, base *ir.Name) bool {
	div, ok := c.boundExpr(v, ir.ODIV).(*ir.BinaryExpr)
	return ok && div.Op() == ir.ODIV && len(div.Init()) == 0 && bound(div.Y, -1) > 0 &&
		len(div.Y.Init()) == 0 && c.stableHeader(div.X) == base
}

// Reversing an index in [0,len(s)) gives another index in the same
// interval. Require the exact range header. No addition can overflow
// and even an empty input is safe because the body never executes.
func (c *checker) reverseIndex(n ir.Node, base *ir.Name) bool {
	n = c.boundExpr(n, ir.OSUB)
	sub, ok := n.(*ir.BinaryExpr)
	if !ok || sub.Op() != ir.OSUB || len(n.Init()) != 0 || n.Type() != types.Types[types.TINT] {
		return false
	}
	key, ok := sub.Y.(*ir.Name)
	if !ok || c.rangeBounds[key] != base {
		return false
	}
	last, ok := sub.X.(*ir.BinaryExpr)
	return ok && last.Op() == ir.OSUB && len(last.Init()) == 0 && bound(last.Y, -1) == 1 &&
		len(last.Y.Init()) == 0 && c.stableHeader(last.X) == base
}

// offsetWindow proves a two-index slice b[i:i+n] or b[i:n+i] where
// i is a stable range key and n is a constant or another range key.
// Compare against the remaining capacity before adding. This proves
// that the addition fits in int even for very large range bounds.
func (c *checker) offsetWindow(n *ir.SliceExpr, capacity int64) (extent, bool) {
	i, ok := n.Low.(*ir.Name)
	if !ok || n.Max != nil || i.Type() != types.Types[types.TINT] {
		return extent{}, false
	}
	add, ok := n.High.(*ir.BinaryExpr)
	if !ok || add.Op() != ir.OADD || add.Type() != i.Type() || len(add.Init()) != 0 {
		return extent{}, false
	}
	width := add.Y
	if add.Y == i {
		width = add.X
	} else if add.X != i {
		return extent{}, false
	}
	end := bound(c.rangeBounds[i], -1)
	if end <= 0 || end-1 > capacity || len(width.Init()) != 0 {
		return extent{}, false
	}
	left := capacity - (end - 1)
	if key, ok := width.(*ir.Name); ok {
		limit := bound(c.rangeBounds[key], -1)
		return extent{capacity: left}, limit > 0 && limit-1 <= left
	}
	size := bound(width, -1)
	return extent{length: size, capacity: left}, size >= 0 && size <= left
}

// endWindow proves endpoints measured from the end of one stable
// header. Subtract from the minimum length instead of adding offsets,
// whose sum could overflow int.
func endWindow(n *ir.SliceExpr, x *ir.Name, e extent) (extent, bool) {
	if len(n.Init()) != 0 || x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() {
		return extent{}, false
	}
	left, right := endOffset(n.Low, x), endOffset(n.High, x)
	if n.High == nil && left >= 0 {
		right = 0
	}
	if right < 0 {
		return extent{}, false
	}
	var length, capacity int64
	if left >= 0 {
		if left < right || left > e.length {
			return extent{}, false
		}
		// The width is exact. The capacity includes the trimmed tail.
		length, capacity = left-right, left
	} else {
		lo := bound(n.Low, 0)
		if lo < 0 || lo > e.length-right || n.Low != nil && len(n.Low.Init()) != 0 {
			return extent{}, false
		}
		length, capacity = e.length-right-lo, e.capacity-lo
	}
	if n.Max != nil {
		// For high = len(x)-right and max = len(x)-limit,
		// high <= max precisely when limit <= right. Only the
		// difference remains as spare capacity in the result.
		limit := endOffset(n.Max, x)
		if n.Op() != ir.OSLICE3 || n.High == nil || limit < 0 || limit > right {
			return extent{}, false
		}
		capacity = length + (right - limit)
	} else if x.Type().IsString() {
		capacity = length
	}
	return extent{length, capacity}, true
}
