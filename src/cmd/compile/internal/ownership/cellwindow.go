// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A saved header is three integer expressions. Each reslice adds its
// low bound to the start and subtracts it from the length and capacity.
// Share the earlier terms across copies so a chain of views uses linear
// space. Only the original declaration evaluates an endpoint.
type cellWindow struct {
	start, length, capacity cellSize
}

type cellSize struct {
	min, max int64
	constant int64
	terms    *cellTerm
}

type cellTerm struct {
	prev     *cellTerm
	endpoint *cellEndpoint
	subtract bool
}

type cellEndpoint struct {
	expr ir.Node
	span indexInterval
	key  *ir.Name // installed only if the whole alias set passes inspection
}

func fixedSize(n int64) cellSize {
	return cellSize{min: n, max: n, constant: n}
}

// A bound is either constant or a single saved endpoint. It can never
// refer to another header, even if that header later changes.
func (v cellSize) shift(by cellSize, subtract bool) cellSize {
	if subtract && v.terms == by.terms {
		return fixedSize(v.constant - by.constant)
	}
	if subtract {
		v.min -= by.max
		v.max -= by.min
		v.constant -= by.constant
	} else {
		v.min += by.min
		v.max += by.max
		v.constant += by.constant
	}
	if by.terms != nil {
		v.terms = &cellTerm{v.terms, by.terms.endpoint, subtract}
	}
	return v
}

// Identical terms cancel. For unrelated values, compare every
// possible pair, including the extremes.
func (v cellSize) atMost(limit cellSize) bool {
	return v.max <= limit.min || v.terms == limit.terms && v.constant <= limit.constant
}

func (v cellSize) value(fn *ir.Func, pos src.XPos) ir.Node {
	var n ir.Node
	if v.constant != 0 || v.terms == nil {
		n = ir.NewBasicLit(pos, types.Types[types.TINT], constant.MakeInt64(v.constant))
	}
	for t := v.terms; t != nil; t = t.prev {
		x := typecheck.Conv(captureLocal(fn, t.endpoint.key), types.Types[types.TINT])
		op := ir.OADD
		if t.subtract {
			op = ir.OSUB
		}
		if n == nil {
			if !t.subtract {
				n = x
				continue
			}
			n = ir.NewInt(pos, 0)
		}
		n = typecheck.Expr(ir.NewBinaryExpr(pos, op, n, x))
	}
	return n
}

func (b cellBinding) bounds() cellWindow {
	if b.window != nil {
		return *b.window
	}
	d := b.owner.dimensions
	return cellWindow{length: fixedSize(d.length), capacity: fixedSize(d.capacity)}
}

// The upper bound on the start and the guaranteed prefix length
// suffice for every admitted index, regardless of the actual header.
func (w cellWindow) elements() int64 { return w.start.max + w.length.min }

// Each role uses its own selection at the same evaluation site. Reuse
// the ordinary index analysis, including reaching definitions, guards,
// purity checks and validation of the lifted scalar after rewriting.
type cellEndpoints func(*ir.SliceExpr, int) (indexInterval, bool)

func proveCellEndpoints(fn *ir.Func, workers workerRoots) cellEndpoints {
	var cache [3]cellIndices
	return func(s *ir.SliceExpr, role int) (indexInterval, bool) {
		if cache[role] == nil {
			cache[role] = proveCellIndices(fn, workers, func(n ir.Node) (ir.Node, int64) {
				if v, ok := n.(*ir.SliceExpr); ok {
					end := [...]ir.Node{v.Low, v.High, v.Max}[role]
					if end != nil && end.Op() != ir.OLITERAL {
						return end, ir.MaxStackVarSize + 1
					}
				}
				return nil, 0
			})
		}
		span, ok := cache[role][s]
		return span, ok
	}
}

func (w cellWindow) sub(s *ir.SliceExpr, proof cellEndpoints, saves *[]*cellEndpoint) (cellWindow, bool) {
	if len(s.Init()) != 0 || s.Op() != ir.OSLICE && s.Op() != ir.OSLICE3 ||
		s.Op().IsSlice3() != (s.Max != nil) || s.Max != nil && s.High == nil {
		return cellWindow{}, false
	}
	sizes := [...]cellSize{{}, w.length, w.capacity}
	for i, end := range [...]ir.Node{s.Low, s.High, s.Max} {
		if end == nil {
			continue
		}
		if len(end.Init()) != 0 {
			return cellWindow{}, false
		}
		if end.Op() == ir.OLITERAL {
			sizes[i] = fixedSize(bound(end, -1))
			continue
		}
		if proof == nil {
			return cellWindow{}, false
		}
		// Slice bounds are pure local expressions. For x:x+k the
		// same int is read twice. Prove the addition cannot overflow
		// before using a common term to retain the exact width.
		if x, ok := s.Low.(*ir.Name); i != 0 && ok {
			if base, k := splitOffset(end); base == x && sizes[0].min >= 0 && k <= w.capacity.min-sizes[0].max {
				sizes[i] = sizes[0].shift(fixedSize(k), false)
				continue
			}
		}
		r, ok := proof(s, i)
		if !ok || r.hi > uint64(w.capacity.min) {
			return cellWindow{}, false
		}
		sizes[i] = fixedSize(int64(r.lo))
		if r.lo != r.hi {
			e := &cellEndpoint{expr: end, span: r}
			*saves = append(*saves, e)
			sizes[i] = cellSize{min: int64(r.lo), max: int64(r.hi), terms: &cellTerm{endpoint: e}}
		}
	}
	lo, hi, limit := sizes[0], sizes[1], sizes[2]
	// An omitted endpoint inherits the actual parent value. In
	// particular its length is already bounded by its capacity even
	// when the intervals of the two overlap.
	if lo.min < 0 || !lo.atMost(hi) || s.High != nil && !hi.atMost(limit) || s.Max != nil && limit.max > w.capacity.min {
		return cellWindow{}, false
	}
	return cellWindow{w.start.shift(lo, false), hi.shift(lo, true), limit.shift(lo, true)}, true
}

// Trace both saved and inline slices. Never drop the evaluation of an
// endpoint or use a bound from the root to justify a child selection.
func (bindings cellBindings) slice(n ir.Node, proof cellEndpoints) cellBinding {
	var steps []*ir.SliceExpr
	for {
		s, ok := n.(*ir.SliceExpr)
		if !ok {
			break
		}
		steps = append(steps, s)
		n = s.X
	}
	x, ok := n.(*ir.Name)
	if !ok || !x.Type().IsSlice() || len(x.Init()) != 0 {
		return cellBinding{}
	}
	b := bindings[x.Canonical()]
	b.endpoints = nil
	if b.owner == nil || len(steps) == 0 {
		return b
	}
	w := b.bounds()
	for _, s := range slices.Backward(steps) {
		var ok bool
		w, ok = w.sub(s, proof, &b.endpoints)
		if !ok {
			return cellBinding{}
		}
	}
	b.window = &w
	return b
}

// Selectors inside and outside a slice element share the same
// evaluation point. Each dimension supplies its own bounds.
func (bindings cellBindings) selection(n ir.Node) (ir.Node, int64) {
	if index, length := arraySelection(n); index != nil {
		return index, length
	}
	return bindings.windowSelection(n)
}

func (bindings cellBindings) windowSelection(n ir.Node) (ir.Node, int64) {
	if at, ok := n.(*ir.IndexExpr); ok {
		if b := bindings.projection(at); b.owner != nil {
			return at.Index, b.bounds().length.min
		}
	}
	return nil, 0
}

// A shifted index must be proved in the source coordinates, before
// widening and adding the offset. Otherwise a negative or oversized
// index might land inside the backing array. An unshifted index may
// retain its dynamic check only if the array has exactly that length.
func (c *cellInspector) index(b cellBinding, at *ir.IndexExpr) {
	w := b.bounds()
	b.owner.elements = max(b.owner.elements, w.elements())
	if indexFits(at.Index, w.length.min) {
		return
	}
	if c.indices == nil {
		c.indices = proveCellIndices(c.fn, c.workers, c.bindings.windowSelection)
	}
	if _, ok := c.indices[at]; !ok {
		if w.start.max != 0 || w.length.min != w.length.max || w.length.min != b.owner.dimensions.length {
			b.owner.invalid = true
			return
		}
		b.owner.checkLength = true
	}
}

func sharedSliceOperand(n ir.Node) ir.Node {
	if len(n.Init()) == 0 {
		switch v := n.(type) {
		case *ir.IndexExpr:
			if v.Op() == ir.OINDEX && v.RType == nil && v.X.Type().IsSlice() {
				return v.X
			}
		case *ir.UnaryExpr:
			if (v.Op() == ir.OLEN || v.Op() == ir.OCAP) && v.X.Type().IsSlice() {
				return v.X
			}
		}
	}
	return nil
}
