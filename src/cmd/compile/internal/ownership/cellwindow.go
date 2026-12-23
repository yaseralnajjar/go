// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
)

// A cellWindow names the first visible element in the original allocation.
// Its length and capacity are relative to that element. Each slicing
// step must validate its own bounds before the offsets can be combined.
type cellWindow struct {
	start int64
	extent
}

func (b cellBinding) bounds() cellWindow {
	if b.window != nil {
		return *b.window
	}
	return cellWindow{extent: b.owner.dimensions}
}

func (w cellWindow) sub(s *ir.SliceExpr) (cellWindow, bool) {
	if len(s.Init()) != 0 || s.Op() != ir.OSLICE && s.Op() != ir.OSLICE3 ||
		s.Op().IsSlice3() != (s.Max != nil) || s.Max != nil && s.High == nil {
		return cellWindow{}, false
	}
	for _, end := range [...]ir.Node{s.Low, s.High, s.Max} {
		if end != nil && (len(end.Init()) != 0 || end.Op() != ir.OLITERAL) {
			return cellWindow{}, false
		}
	}
	lo, hi, limit := bound(s.Low, 0), bound(s.High, w.length), bound(s.Max, w.capacity)
	if lo < 0 || lo > hi || hi > limit || limit > w.capacity {
		return cellWindow{}, false
	}
	return cellWindow{w.start + lo, extent{hi - lo, limit - lo}}, true
}

// Trace both saved and inline slices. Never drop the evaluation of an
// endpoint or use a bound from the root to justify a child selection.
func (bindings cellBindings) slice(n ir.Node) cellBinding {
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
	if b.owner == nil || len(steps) == 0 {
		return b
	}
	w := b.bounds()
	for _, s := range slices.Backward(steps) {
		var ok bool
		w, ok = w.sub(s)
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
			return at.Index, b.bounds().length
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
	b.owner.elements = max(b.owner.elements, w.start+w.length)
	if indexFits(at.Index, w.length) {
		return
	}
	if c.indices == nil {
		c.indices = proveCellIndices(c.fn, c.workers, c.bindings.windowSelection)
	}
	if _, ok := c.indices[at]; !ok {
		if w.start != 0 || w.length != b.owner.dimensions.length {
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
