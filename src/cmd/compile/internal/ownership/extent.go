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
	if !ok || !view(x.Type()) {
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

// minimumLength recognizes conditions whose true branch guarantees
// a lower bound on the length of a named slice.
func minimumLength(n ir.Node) (*ir.Name, int64) {
	cond, ok := n.(*ir.BinaryExpr)
	if !ok {
		return nil, 0
	}
	length, ok := cond.X.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN {
		return nil, 0
	}
	x, ok := length.X.(*ir.Name)
	if !ok || !view(x.Type()) {
		return nil, 0
	}
	limit := bound(cond.Y, -1)
	switch cond.Op() {
	case ir.OGT:
		if limit == math.MaxInt64 {
			return nil, 0
		}
		limit++
	case ir.OGE, ir.OEQ:
	default:
		return nil, 0
	}
	return x, limit
}

// A true length comparison dominates the then block. Restore the
// previous bound even when that block ends in a break or return.
func (c *checker) then(n *ir.IfStmt) ir.Nodes {
	x, limit := minimumLength(n.Cond)
	e := c.extents[x]
	if limit <= e.length {
		return c.block(n.Body)
	}
	c.setExtent(x, extent{limit, max(limit, e.capacity)})
	body := c.block(n.Body)
	c.setExtent(x, e)
	return body
}
