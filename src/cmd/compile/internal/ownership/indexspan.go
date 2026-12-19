// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

func indexFits(index ir.Node, length int64) bool {
	return indexIntervals(nil).fits(index, length)
}

func (facts indexIntervals) fits(index ir.Node, length int64) bool {
	if length <= 0 {
		return false
	}
	_, high := facts.span(index)
	return high < uint64(length)
}

func indexTypeMax(t *types.Type) uint64 {
	width := t.Size() * 8
	if !t.IsUnsigned() {
		width--
	}
	return uint64(math.MaxUint64) >> (64 - width)
}

// indexSpan bounds every possible value of an integer subscript,
// independently of the length of the object being indexed. Use an
// inclusive upper bound so MaxUint64 can represent an unknown index.
func indexSpan(index ir.Node) (low, high uint64) {
	return indexIntervals(nil).span(index)
}

// span returns inclusive bounds for the value after evaluation in
// its own type. A signed value of unknown sign cannot establish any
// bound. For unsigned values the full type range is always safe,
// even after truncation or wraparound.
func (facts indexIntervals) span(index ir.Node) (low, high uint64) {
	if x, ok := index.(*ir.Name); ok {
		if r, known := facts[x]; known {
			return r.lo, r.hi
		}
	}
	if k := bound(index, -1); k >= 0 {
		return uint64(k), uint64(k)
	}
	// Untyped constants have no machine width. A negative or oversized
	// literal that bound could not represent cannot justify a loan.
	t := index.Type()
	if t == nil || t.IsUntyped() || !t.IsInteger() {
		return 0, math.MaxUint64
	}
	limit := indexTypeMax(t)
	switch n := index.(type) {
	case *ir.ConvExpr:
		if (n.Op() == ir.OCONV || n.Op() == ir.OCONVNOP) && n.X.Type().IsInteger() {
			if lo, hi := facts.span(n.X); hi <= limit {
				return lo, hi
			}
		}
	case *ir.BinaryExpr:
		if lo, hi, ok := facts.arithmetic(n, limit); ok {
			return lo, hi
		}
	}
	if t.IsUnsigned() {
		return 0, limit
	}
	return 0, math.MaxUint64
}

// Check the room for a result before computing its endpoints. A mask
// or remainder can give an upper bound without being monotone. The
// checker still visits both operands and handles any possible trap.
func (facts indexIntervals) arithmetic(n *ir.BinaryExpr, limit uint64) (lo, hi uint64, ok bool) {
	switch n.Op() {
	case ir.OAND:
		// A nonnegative operand clears the sign bit. The result is
		// no larger than either nonnegative operand.
		_, xhi := facts.span(n.X)
		_, yhi := facts.span(n.Y)
		return 0, min(xhi, yhi), true
	case ir.ORSH, ir.OLSH:
		xlo, xhi := facts.span(n.X)
		if xhi > limit {
			break
		}
		k := bound(n.Y, -1)
		if n.Op() == ir.ORSH {
			if k < 0 {
				return 0, xhi, true
			}
			return xlo >> k, xhi >> k, true
		}
		if k >= 0 && xhi <= limit>>k {
			return xlo << k, xhi << k, true
		}
	case ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV, ir.OMOD:
		xlo, xhi := facts.span(n.X)
		ylo, yhi := facts.span(n.Y)
		if xhi > limit || yhi > limit {
			break
		}
		switch n.Op() {
		case ir.OADD:
			if xhi <= limit-yhi {
				return xlo + ylo, xhi + yhi, true
			}
		case ir.OSUB:
			if xlo >= yhi {
				return xlo - yhi, xhi - ylo, true
			}
		case ir.OMUL:
			if yhi == 0 || xhi <= limit/yhi {
				return xlo * ylo, xhi * yhi, true
			}
		case ir.ODIV:
			if ylo > 0 {
				return xlo / yhi, xhi / ylo, true
			}
		case ir.OMOD:
			if ylo > 0 {
				return 0, min(xhi, yhi-1), true
			}
		}
	}
	return 0, 0, false
}
