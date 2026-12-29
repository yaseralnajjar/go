// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A simultaneous swap preserves every element and the slice's storage.
// Only match side-effect-free indices. Evaluating a general expression
// just once could hide a call or change which elements the RHS reads.
func (c *checker) pointerSwap(as *ir.AssignListStmt) ir.Node {
	if as.Op() != ir.OAS2 || as.Def || len(as.Init()) != 0 || len(as.Lhs) != 2 || len(as.Rhs) != 2 {
		return nil
	}
	first, ok := as.Lhs[0].(*ir.IndexExpr)
	if !ok || first.Op() != ir.OINDEX {
		return nil
	}
	s := c.pointerSliceOwner(first.X)
	if s == nil {
		return nil
	}
	var indices [2]ir.Node
	for i, x := range as.Lhs {
		dst, ok := x.(*ir.IndexExpr)
		src, read := as.Rhs[1-i].(*ir.IndexExpr)
		if !ok || !read || dst.Op() != ir.OINDEX || src.Op() != ir.OINDEX || dst.X != s || src.X != s ||
			dst.RType != nil || src.RType != nil || len(dst.Init()) != 0 || len(src.Init()) != 0 ||
			!sameSwapIndex(s, dst.Index, src.Index) {
			return nil
		}
		c.value(dst.Index)
		c.proveIndex(dst)
		if !dst.Bounded() {
			reject(dst, "pointer swap requires proven indices")
			return as
		}
		// Normalize typed constants before recording the operation.
		// The independent check reads this IR before constant folding.
		indices[i] = dst.Index
		if k := bound(dst.Index, -1); k >= 0 {
			indices[i] = ir.NewBasicLit(dst.Index.Pos(), types.Types[types.TINT], dst.Index.Val())
		}
	}
	if c.pinned[s] || c.observed[s] || c.rangeBorrows(s) || c.frame != nil {
		reject(as, "pointer swap requires an exclusive slice")
		return as
	}
	return typecheck.Call(as.Pos(), typecheck.LookupRuntime("ownershipSwapPointers", s.Type().Elem()), ir.Nodes{s, indices[0], indices[1]}, false)
}

func sameSwapIndex(s *ir.Name, a, b ir.Node) bool {
	if len(a.Init()) != 0 || len(b.Init()) != 0 {
		return false
	}
	if i := bound(a, -1); i >= 0 {
		return bound(b, -1) == i
	}
	return fromEnd(a, s, maxOwnedBytes) && fromEnd(b, s, maxOwnedBytes) &&
		bound(a.(*ir.BinaryExpr).Y, -1) == bound(b.(*ir.BinaryExpr).Y, -1)
}
