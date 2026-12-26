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

// Resolve a chain of local header copies and projections. Each step
// must preserve the element layout and have a single named source.
// This recovers the candidate drop slot, not proof of a live loan.
func sliceTransferOwner(value ir.Node) *ir.Name {
	h, _ := value.(*ir.Name)
	if v, ok := value.(*ir.SliceExpr); ok {
		h = sliceProjection(v)
	}
	var seen ir.NameSet
	for h != nil {
		parent := sliceHeaderSource(h)
		if parent == nil {
			break
		}
		if seen.Has(h) {
			return nil
		}
		seen.Add(h)
		h = parent
	}
	return h
}

func sliceHeaderSource(h *ir.Name) *ir.Name {
	as, ok := h.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != h || as.Y == nil || !fixedSlice(h.Type()) || !types.Identical(h.Type(), as.Y.Type()) {
		return nil
	}
	switch v := as.Y.(type) {
	case *ir.SliceExpr:
		return sliceProjection(v)
	case *ir.Name:
		return v
	}
	return nil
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
	if p == nil || p == h {
		return p
	}
	// Recheck each link against the independently reconstructed view
	// graph. The forward flow proof checks its storage generation.
	for h != p {
		b := a.views[h]
		if b.owner != p || b.source == nil || b.source != sliceHeaderSource(h) || a.reassigned(h) {
			return nil
		}
		h = b.source
	}
	// Retained storage may describe an older generation.
	for _, save := range a.saves {
		if save.Owner == p {
			return nil
		}
	}
	return p
}
