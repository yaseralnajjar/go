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

// An indexInterval describes indices lo + k*step up to and including
// hi. Both endpoints belong to the progression. A singleton has step
// zero. The endpoints alone suffice for a bounds check.
type indexInterval struct {
	lo, hi, step uint64
}

func interval(lo, hi uint64) indexInterval {
	if lo == hi {
		return indexInterval{lo, hi, 0}
	}
	return indexInterval{lo, hi, 1}
}

func gcd(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func (facts indexIntervals) span(index ir.Node) (low, high uint64) {
	r := facts.interval(index)
	return r.lo, r.hi
}

// A signed value of unknown sign cannot establish any bound. For
// unsigned values the full type range is safe, even after truncation
// or wraparound. Neither fallback preserves a stride.
func (facts indexIntervals) interval(index ir.Node) indexInterval {
	return facts.evaluate(index, nil)
}

func (facts indexIntervals) evaluate(index ir.Node, calls *indexCalls) indexInterval {
	return indexState{values: facts}.evaluate(index, calls)
}

func (facts indexState) evaluate(index ir.Node, calls *indexCalls) indexInterval {
	if x, ok := index.(*ir.Name); ok {
		if r, known := facts.values[x]; known {
			return r
		}
	}
	if k := bound(index, -1); k >= 0 {
		return interval(uint64(k), uint64(k))
	}
	t := index.Type()
	if t == nil || t.IsUntyped() || !t.IsInteger() {
		return interval(0, math.MaxUint64)
	}
	limit := indexTypeMax(t)
	switch n := index.(type) {
	case *ir.UnaryExpr:
		if x, ok := n.X.(*ir.Name); ok && n.Op() == ir.ONEG && t.IsSigned() && x.Type() == t {
			// Negating the most negative value wraps at the original
			// width, even when the result is subsequently widened.
			if b, ok := facts.signed[x]; ok && b.hi <= 0 && b.lo >= -int64(limit) {
				return interval(uint64(-b.hi), uint64(-b.lo))
			}
		}
	case *ir.ConvExpr:
		if (n.Op() == ir.OCONV || n.Op() == ir.OCONVNOP) && n.X.Type().IsInteger() {
			if x := facts.evaluate(n.X, calls); x.hi <= limit {
				return x
			}
		}
	case *ir.CallExpr:
		if calls != nil {
			if r, ok := calls.result(facts.values, n); ok && r.hi <= limit {
				return r
			}
		}
	case *ir.BinaryExpr:
		if r, ok := facts.arithmetic(n, limit, calls); ok {
			return r
		}
	}
	if t.IsUnsigned() {
		return interval(0, limit)
	}
	return interval(0, math.MaxUint64)
}

// Compute endpoints and steps only after ruling out overflow. A mask
// or remainder can give an upper bound without being monotone. The
// checker still visits both operands and handles any possible trap.
func (facts indexState) arithmetic(n *ir.BinaryExpr, limit uint64, calls *indexCalls) (indexInterval, bool) {
	switch n.Op() {
	case ir.OAND:
		// A nonnegative operand clears the sign bit. A constant
		// mask also clears every bit below its lowest set bit.
		x, y := facts.evaluate(n.X, calls), facts.evaluate(n.Y, calls)
		r := interval(0, min(x.hi, y.hi))
		if x.step == 0 && r.hi == x.hi || y.step == 0 && r.hi == y.hi {
			r.step = r.hi & -r.hi
		}
		return r, true
	case ir.ORSH, ir.OLSH:
		x := facts.evaluate(n.X, calls)
		if x.hi > limit {
			break
		}
		k := bound(n.Y, -1)
		if n.Op() == ir.ORSH {
			if k < 0 {
				return interval(0, x.hi), true
			}
			return interval(x.lo>>k, x.hi>>k), true
		}
		if k >= 0 && x.hi <= limit>>k {
			return indexInterval{x.lo << k, x.hi << k, x.step << k}, true
		}
	case ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV, ir.OMOD:
		x, y := facts.evaluate(n.X, calls), facts.evaluate(n.Y, calls)
		if x.hi > limit || y.hi > limit {
			break
		}
		switch n.Op() {
		case ir.OADD:
			if x.hi <= limit-y.hi {
				return indexInterval{x.lo + y.lo, x.hi + y.hi, gcd(x.step, y.step)}, true
			}
		case ir.OSUB:
			if x.lo >= y.hi {
				return indexInterval{x.lo - y.hi, x.hi - y.lo, gcd(x.step, y.step)}, true
			}
		case ir.OMUL:
			if y.hi == 0 || x.hi <= limit/y.hi {
				// Expand (x.lo + i*x.step) * (y.lo + j*y.step).
				// Each coefficient fits because the product fits.
				step := gcd(gcd(x.lo*y.step, y.lo*x.step), x.step*y.step)
				return indexInterval{x.lo * y.lo, x.hi * y.hi, step}, true
			}
		case ir.ODIV:
			if y.lo > 0 {
				return interval(x.lo/y.hi, x.hi/y.lo), true
			}
		case ir.OMOD:
			if y.lo > 0 {
				return interval(0, min(x.hi, y.hi-1)), true
			}
		}
	}
	return indexInterval{}, false
}
