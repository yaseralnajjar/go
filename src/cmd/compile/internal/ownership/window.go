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

// Recognize s[end-len(t):end] and slices with a single endpoint.
// A guarded length or its distance from the end of the base can
// bound either a prefix or a suffix. No minimum result length follows.
func (c *checker) boundedWindow(n *ir.SliceExpr, base *ir.Name) bool {
	if n.Max != nil {
		return false
	}
	if n.Low != nil && n.High != nil {
		return c.windowStart(n.Low, base, c.rangeEnd(n.High))
	}
	endpoint := n.Low
	if endpoint == nil {
		endpoint = n.High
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
	return w != nil && slices.Contains(c.lengthOrder, lengthPair{w, base})
}

// Reversing an index in [0,len(s)) gives another index in the same
// interval. Require the exact range header. No addition can overflow
// and even an empty input is safe because the body never executes.
func (c *checker) reverseIndex(n ir.Node, base *ir.Name) bool {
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
