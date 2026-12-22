// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A rotation changes the values in slots without changing which slots
// own allocations. There are no acquisitions, releases or partial stores.
// Keep the assignment intact through escape analysis so the frame audit
// can check it independently.
func pointerRotation(as *ir.AssignListStmt) bool {
	return ownerRotation(as, func(dst, src *ir.Name) bool { return pointer(dst.Type()) })
}

// All transfers are simultaneous. In particular, remove a source from
// the destination set as soon as it is consumed, even on a self edge.
func ownerRotation(as *ir.AssignListStmt, eligible func(dst, src *ir.Name) bool) bool {
	if as.Op() != ir.OAS2 || as.Def || len(as.Init()) != 0 || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
		return false
	}
	var names ir.NameSet
	for _, v := range as.Lhs {
		p, ok := v.(*ir.Name)
		if !ok || p.Class != ir.PAUTO || p.Type() == nil || names.Has(p) {
			return false
		}
		names.Add(p)
	}
	for i, v := range as.Rhs {
		p, ok := v.(*ir.Name)
		dst := as.Lhs[i].(*ir.Name)
		if !ok || !names.Has(p) || !types.Identical(dst.Type(), p.Type()) || !eligible(dst, p) {
			return false
		}
		delete(names, p)
	}
	return true
}

func (c *checker) rotateFrame(as *ir.AssignListStmt) bool {
	if c.frame == nil || !pointerRotation(as) {
		return false
	}
	for _, x := range as.Lhs {
		p := x.(*ir.Name)
		if c.frame[p] == nil || !c.independentSlot(p) || c.live[p] <= 0 || !slices.Contains(c.heap, p) ||
			c.pinned[p] || c.observed[p] || c.borrowRoots[p] != nil {
			return false
		}
		for _, loop := range c.loops {
			if loop.rangeRoot == p {
				return false
			}
		}
	}
	return true
}

// Reconstruct the permutation from the final IR. Each acquisition is
// unique, and each side must name each participating slot exactly once.
// A slot's release must be valid for every allocation that can reach it.
func (a *fixedAudit) rotation(as *ir.AssignListStmt, parent ir.Node) bool {
	if as.Op() != ir.OAS2 || as.Def || len(as.Init()) != 0 || len(as.Lhs) != len(as.Rhs) || len(as.Lhs) < 2 ||
		parent == nil || a.statements[as] != parent {
		return false
	}
	var inputs, outputs ir.NameSet
	for i, v := range as.Lhs {
		dst, dok := v.(*ir.Name)
		src, sok := as.Rhs[i].(*ir.Name)
		if !dok || !sok || outputs.Has(dst) || inputs.Has(src) || !a.rotated.Has(dst) || !a.rotated.Has(src) ||
			!a.defined[dst] || !a.defined[src] || a.owners[dst].bytes != a.owners[src].bytes ||
			!types.IdenticalStrict(dst.Type(), src.Type()) {
			return false
		}
		outputs.Add(dst)
		inputs.Add(src)
	}
	for x := range inputs {
		if !outputs.Has(x) {
			return false
		}
	}
	return true
}

// Retaining a projection would tie its lifetime to a slot whose
// allocation can change. Only direct data accesses are supported.
// The ordinary frame checks still verify acquisition and release.
func (a *fixedAudit) rotationUses(fn *ir.Func) bool {
	a.rotations = make(map[*ir.AssignListStmt]bool)
	var checked ir.NameSet
	var visit func(ir.Node, ir.Node, bool) bool
	visit = func(n, parent ir.Node, projected bool) bool {
		if as, ok := n.(*ir.AssignListStmt); ok && len(as.Lhs) > 0 {
			if p, ok := as.Lhs[0].(*ir.Name); ok && a.rotated.Has(p) {
				if _, seen := a.rotations[as]; projected || seen {
					return false
				}
				a.rotations[as] = false
				for _, x := range as.Lhs {
					p, ok := x.(*ir.Name)
					if !ok || !a.rotated.Has(p) {
						return false
					}
					checked.Add(p)
				}
				// uses checks the assignment against the live definitions.
				return true
			}
		}
		if x, ok := n.(*ir.Name); ok && a.rotated.Has(x.Canonical()) {
			if x.IsClosureVar() || projected {
				return false
			}
			switch p := parent.(type) {
			case *ir.Decl:
				return p.X == x
			case *ir.AssignStmt:
				return a.owners[x].def == p && p.X == x
			case *ir.StarExpr:
				return p.Op() == ir.ODEREF && p.X == x
			case *ir.SelectorExpr:
				return p.Op() == ir.ODOTPTR && p.X == x
			case *ir.IndexExpr:
				return p.Op() == ir.OINDEX && p.X == x
			case *ir.CallExpr:
				return borrowRuntimeCall(p) == "ownershipFree" && len(p.Args) == 2 && p.Args[0] == x
			}
			return false
		}
		switch n.(type) {
		case *ir.AddrExpr, *ir.SliceExpr:
			projected = true
		}
		return !ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return !visit(child, n, projected) })
	}
	return visit(fn, nil, false) && len(checked) == len(a.rotated)
}
