// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// In a decoder, n <= len(s) can precede the test that establishes a
// minimum n. Combine the two facts at the read, within their common
// scope. The limit must refer to the same unchanged header.
func (c *checker) impliedLength(x *ir.Name) int64 {
	var length int64
	for _, limit := range c.limits {
		if limit.header != x || limit.low == nil {
			continue
		}
		lo, _ := c.integerBounds(limit.low)
		length = max(length, lo)
		if lo < 0 {
			length = max(length, c.tableWidth(limit.low))
		}
	}
	return length
}

// A packed byte table can store a width in its low bits. For
// n := int(tag & mask), use only tags from the constant array that
// satisfy the comparisons dominating this read. A missing entry
// could be zero, so require a dense positional initializer.
func (c *checker) tableWidth(n *ir.Name) int64 {
	conv, ok := c.boundExpr(n, ir.OCONV).(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONV || !conv.Type().IsKind(types.TINT) || len(conv.Init()) != 0 {
		return 0
	}
	bits, ok := conv.X.(*ir.BinaryExpr)
	if !ok || bits.Op() != ir.OAND || !bits.Type().IsKind(types.TUINT8) || len(bits.Init()) != 0 {
		return 0
	}
	mask := bound(bits.Y, -1)
	tag, ok := bits.X.(*ir.Name)
	if !ok || tag.Class != ir.PAUTO || tag.Curfn != c.fn || tag.IsClosureVar() || mask <= 0 || ir.Reassigned(tag) {
		return 0
	}
	def, ok := tag.Defn.(*ir.AssignStmt)
	if !ok || !def.Def || def.X != tag {
		return 0
	}
	idx, ok := def.Y.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || len(idx.Init()) != 0 {
		return 0
	}
	table, ok := idx.X.(*ir.Name)
	if !ok || !privateTable(table) || !table.Type().Elem().IsKind(types.TUINT8) {
		return 0
	}
	init, ok := table.Defn.(*ir.AssignStmt)
	if !ok || init.X != table || len(init.Init()) != 0 {
		return 0
	}
	array, ok := init.Y.(*ir.CompLitExpr)
	if !ok || array.Op() != ir.OARRAYLIT || int64(len(array.List)) != table.Type().NumElem() || len(array.Init()) != 0 {
		return 0
	}
	lo, hi := c.integerBounds(tag)
	return maskedWidth(array.List, mask, lo, hi)
}

// If the interval excludes all rows there is no witness to a width.
// Keep the ordinary bounds check in that case.
func maskedWidth(rows ir.Nodes, mask, lo, hi int64) int64 {
	minimum := int64(256)
	for _, e := range rows {
		v := bound(e, -1)
		if v < 0 || v > 255 || len(e.Init()) != 0 {
			return 0
		}
		if lo <= v && v <= hi {
			minimum = min(minimum, v&mask)
		}
	}
	if minimum == 256 {
		return 0
	}
	return minimum
}
