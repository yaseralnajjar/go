// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"unique"

	"cmd/compile/internal/ir"
)

var denseWindow unique.Handle[ir.OwnershipPattern]

// project selects [start, end) within every innermost object of size
// parent. A nonzero step selects width bytes at each step in that range.
// Work from the inside out. Shrinking each enclosing window moves its
// bounds by the same amounts without changing its distance to the next.
func (l loan) project(parent, start, end, width, step int64) loan {
	if l.Stride == 0 || start < 0 || start >= end || end > parent {
		return l
	}
	size := int64(l.Width)
	if l.Inner != denseWindow {
		child := l.window(0).project(parent, start, end, width, step)
		start, end = child.lo, child.hi
		l.Inner = unique.Make(child.OwnershipPattern)
	} else if size != parent {
		return l
	} else if step != 0 {
		l.Inner = unique.Make(ir.OwnershipPattern{Width: uint32(width), Stride: uint32(step)})
	}
	l.lo += start
	l.hi -= size - end
	l.Width = uint32(end - start)
	return l
}

func (l loan) accessWidth() int64 {
	if l.Stride == 0 {
		return l.hi - l.lo
	}
	return int64(l.Width)
}

// window returns the contents of one repetition relative to a common
// origin. Root identity has already been checked by the caller.
func (l loan) window(at int64) loan {
	w := loan{lo: at, hi: at + l.accessWidth()}
	if l.Inner != denseWindow {
		w.OwnershipPattern = l.Inner.Value()
	}
	return w
}

// Every possible difference of starts is congruent to r.lo-l.lo
// modulo the gcd of the strides. Ignore the ends of the progressions,
// which can only add possible overlaps. A dense access has one start.
func (l loan) overlaps(r loan) bool {
	for {
		if l.lo == l.hi || r.lo == r.hi {
			return false
		}
		if l.hi < 0 || r.hi < 0 {
			return true
		}
		if l.hi <= r.lo || r.hi <= l.lo {
			return false
		}
		if l.Stride == 0 && r.Stride == 0 {
			return true
		}
		g := int64(gcd(uint64(l.Stride), uint64(r.Stride)))
		d := (r.lo - l.lo) % g
		if d < 0 {
			d += g
		}
		a, b := l.accessWidth(), r.accessWidth()
		right, left := d < a, g-d < b
		if !right && !left {
			return false
		}
		if l.Inner == denseWindow && r.Inner == denseWindow {
			return true
		}
		// When only one relative position could overlap, compare the
		// contents of those windows. Otherwise avoid branching over all
		// alignments by using a superset of the possible leaf starts.
		switch {
		case right && !left && d+g >= a:
			l, r = l.window(0), r.window(d)
		case left && !right && 2*g-d >= b:
			l, r = l.window(g-d), r.window(0)
		default:
			l, r = l.flatten(), r.flatten()
		}
	}
}

// Each leaf starts at lo plus a sum of multiples of the strides.
func (l loan) flatten() loan {
	for l.Inner != denseWindow {
		child := l.Inner.Value()
		l.Stride = uint32(gcd(uint64(l.Stride), uint64(child.Stride)))
		l.Width, l.Inner = child.Width, child.Inner
	}
	return l
}
