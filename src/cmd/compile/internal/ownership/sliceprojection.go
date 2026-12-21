// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A projection can change all three header words. It still refers to
// exactly one allocation. Evaluate the bounds with the ordinary borrow
// checks before selecting a channel or running deferred calls.
func sliceProjection(v *ir.SliceExpr) *ir.Name {
	p, ok := v.X.(*ir.Name)
	if !ok || v.Op() != ir.OSLICE && v.Op() != ir.OSLICE3 || len(v.Init()) != 0 ||
		!fixedSlice(p.Type()) || !types.Identical(p.Type(), v.Type()) {
		return nil
	}
	return p
}

// Recover the drop slot independently of the header carrying the view.
// Only a single local projection may separate the two. The checker and
// the final frame audit each have to prove that the loan is current.
func sliceTransferOwner(value ir.Node) *ir.Name {
	if v, ok := value.(*ir.SliceExpr); ok {
		return sliceProjection(v)
	}
	h, ok := value.(*ir.Name)
	if !ok {
		return nil
	}
	if as, ok := h.Defn.(*ir.AssignStmt); ok && as.X == h {
		if v, ok := as.Y.(*ir.SliceExpr); ok {
			return sliceProjection(v)
		}
	}
	return h
}

func (c *checker) sliceHeader(value ir.Node, owner *ir.Name) bool {
	h, ok := value.(*ir.Name)
	return ok && (h == owner || c.borrowRoots[h] == owner && c.reborrows[h].root == owner)
}

func (a *fixedAudit) sliceHeader(value ir.Node) *ir.Name {
	h, ok := value.(*ir.Name)
	if !ok {
		return nil
	}
	p := sliceTransferOwner(h)
	if h != p {
		b := a.views[h]
		if p == nil || b.source != p || b.owner != p || b.first != h || ir.Reassigned(h) {
			return nil
		}
		// Retained storage may describe an older generation.
		for _, save := range a.saves {
			if save.Owner == p {
				return nil
			}
		}
	}
	return p
}
