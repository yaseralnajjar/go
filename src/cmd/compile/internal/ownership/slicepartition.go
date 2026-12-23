// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
)

// A full prefix s[:i:i] and a suffix s[i:] grant access to disjoint
// storage. An ordinary prefix s[:i] still grants access through cap(s).
// Keep this relation local to one call. It neither shortens the lifetime
// of the backing store nor establishes a bound for indexing either side.
type slicePartition struct {
	header, low, limit *ir.Name // nil endpoints denote zero and cap(header)
}

func (p slicePartition) disjoint(q slicePartition, limits []sliceLimit, order callOrder) bool {
	if p.header == nil || p.header != q.header {
		return false
	}
	before := func(a, b slicePartition) bool {
		return a.limit != nil && b.low != nil && (a.limit == b.low || order.before(a.limit, b.low) || slices.Contains(limits, sliceLimit{low: a.limit, high: b.low}))
	}
	return before(p, q) || before(q, p)
}

func (c *checker) slicePartition(arg ir.Node) slicePartition {
	// Resolve one saved view. The header and endpoint must both
	// retain the same value between its definition and the call.
	stable := func(x *ir.Name) bool {
		return x.Curfn == c.fn && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) && !x.IsClosureVar() && !x.Addrtaken() && !ir.Reassigned(x)
	}
	if x, ok := arg.(*ir.Name); ok {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x || !view(x.Type()) || !stable(x) {
			return slicePartition{}
		}
		arg = as.Y
	}
	s, ok := arg.(*ir.SliceExpr)
	if !ok || !s.Bounded() || len(s.Init()) != 0 || !view(s.Type()) {
		return slicePartition{}
	}
	header, ok := s.X.(*ir.Name)
	if !ok || !view(header.Type()) || !stable(header) {
		return slicePartition{}
	}
	low, _ := s.Low.(*ir.Name)
	if s.Low != nil && (low == nil || !stable(low)) {
		return slicePartition{}
	}
	var limit *ir.Name
	switch s.Op() {
	case ir.OSLICE3:
		limit, _ = s.Max.(*ir.Name)
		// The maximum, not the visible length, bounds the callee’s reach.
		if limit == nil || !stable(limit) {
			return slicePartition{}
		}
	case ir.OSLICE:
		if s.Max != nil || s.High != nil || low == nil {
			return slicePartition{}
		}
	default:
		return slicePartition{}
	}
	return slicePartition{header, low, limit}
}
