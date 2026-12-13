// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"math"
)

// Both values are lower bounds. A local slice header is either immutable
// or updated only by self-append, and no checked call can mutate a caller's
// header. Facts about a name therefore survive calls and element stores.
type extent struct{ length, capacity int64 }

func (c *checker) setExtent(p *ir.Name, e extent) {
	if c.extents == nil {
		c.extents = make(map[*ir.Name]extent)
	}
	c.extents[p] = e
}

// Record only an append that every following statement in this function
// body must have passed. Nested appends preserve the old lower bound.
func (c *checker) extend(p *ir.Name, count int) {
	if c.depth != 1 || c.live[p] != 1 {
		return
	}
	e := c.extents[p]
	if e.length <= math.MaxInt64-int64(count) {
		e.length += int64(count)
		e.capacity = max(e.length, e.capacity)
		c.setExtent(p, e)
	}
}

// A successful slice operation establishes facts about the new header
// even when the ordinary dynamic bounds check has to stay in place.
// The upper limit for a two-index slice is cap, not len.
func (c *checker) viewExtent(n *ir.SliceExpr) extent {
	x, ok := n.X.(*ir.Name)
	if !ok || !view(x.Type()) && !x.Type().IsString() {
		return extent{}
	}
	e := c.extents[x]
	lo := bound(n.Low, 0)
	hi := bound(n.High, e.length)
	limit := bound(n.Max, e.capacity)
	if lo < 0 || hi < lo || limit < hi {
		return extent{}
	}
	if limit <= e.capacity && (n.Max == nil || n.High != nil) {
		n.SetBounded(true)
	}
	return extent{hi - lo, limit - lo}
}

// lengthBounds returns lower bounds on the true and false edges of a
// length comparison. Strings have immutable bytes but their header may
// be rebound. Only use a comparison when the header is stable.
func lengthBounds(n ir.Node) (x *ir.Name, yes, no int64) {
	cond, ok := n.(*ir.BinaryExpr)
	if !ok {
		return nil, 0, 0
	}
	length, ok := cond.X.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN {
		return nil, 0, 0
	}
	x, ok = length.X.(*ir.Name)
	if !ok || !view(x.Type()) && !(x.Type().IsString() && !x.IsClosureVar() && !ir.Reassigned(x)) {
		return nil, 0, 0
	}
	limit := bound(cond.Y, -1)
	if limit < 0 {
		return nil, 0, 0
	}
	switch cond.Op() {
	case ir.OGT:
		if limit < math.MaxInt64 {
			yes = limit + 1
		}
	case ir.OGE:
		yes = limit
	case ir.OLT:
		no = limit
	case ir.OLE:
		if limit < math.MaxInt64 {
			no = limit + 1
		}
	case ir.OEQ:
		yes = limit
		if limit == 0 {
			no = 1
		}
	case ir.ONE:
		if limit == 0 {
			yes = 1
		}
	}
	return x, yes, no
}

func (c *checker) requireLength(x *ir.Name, limit int64) {
	if e := c.extents[x]; limit > e.length {
		c.setExtent(x, extent{limit, max(limit, e.capacity)})
	}
}

// A comparison dominates only its own arm, even when a nested arm
// breaks or returns. The join handles unconditional early exits.
func (c *checker) guardedBlock(list ir.Nodes, x *ir.Name, limit int64) ir.Nodes {
	e := c.extents[x]
	if limit <= e.length {
		return c.block(list)
	}
	c.requireLength(x, limit)
	body := c.block(list)
	c.setExtent(x, e)
	return body
}

func (c *checker) proveIndex(n *ir.IndexExpr) {
	i := bound(n.Index, -1)
	x, ok := n.X.(*ir.Name)
	if !ok {
		return
	}
	length := c.extents[x].length
	if x.Type().IsArray() {
		length = x.Type().NumElem()
	}
	if i >= 0 && i < length {
		n.SetBounded(true)
		return
	}
	// The frontend rewrites an index-only range over a fixed array
	// to a range over its constant length. A numeric bound applies
	// to any array or view with enough proven elements.
	if key, ok := n.Index.(*ir.Name); ok {
		source := c.rangeBounds[key]
		if limit := bound(source, -1); source == x || limit > 0 && limit <= length {
			n.SetBounded(true)
		}
	}
}

// A range declaration scopes the index to the body. Go's reassignment
// oracle checks writes including those in closures, multi-assignments
// and nested ranges. Keep the exact header, not just its backing owner:
// another view can be shorter. Checked slice bindings cannot shrink.
func rangeBounds(fn *ir.Func) map[*ir.Name]ir.Node {
	var bounds map[*ir.Name]ir.Node
	var writes ir.ReassignOracle
	ir.VisitList(fn.Body, func(n ir.Node) {
		r, ok := n.(*ir.RangeStmt)
		if !ok || !r.Def {
			return
		}
		key, ok := r.Key.(*ir.Name)
		if !ok || key.Defn != r || key.Curfn != fn || key.Addrtaken() || ir.IsBlank(key) {
			return
		}
		source := r.X
		if length, ok := source.(*ir.UnaryExpr); ok && length.Op() == ir.OLEN {
			source = length.X
		}
		x, ok := source.(*ir.Name)
		if bound(source, -1) <= 0 && (!ok || !view(x.Type()) && !x.Type().IsArray() && !x.Type().IsString()) {
			return
		}
		if bounds == nil {
			writes.Init(fn)
			bounds = make(map[*ir.Name]ir.Node)
		}
		if !writes.Reassigned(key) && (x == nil || !x.Type().IsString() || !x.Addrtaken() && !writes.Reassigned(x)) {
			bounds[key] = source
		}
	})
	return bounds
}
