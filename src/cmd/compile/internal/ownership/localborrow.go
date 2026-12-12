// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
)

// A local borrow retains the source pointer and its Go evaluation order.
// Each use borrows the original scalar slot. Neither binding owns storage.
func localBorrows(fn *ir.Func) map[*ir.Name]ir.OwnershipLocalBorrow {
	var borrows map[*ir.Name]ir.OwnershipLocalBorrow
	for _, p := range fn.Dcl {
		if p.Class != ir.PAUTO || p.Curfn != fn || p.AutoTemp() || !p.Type().IsPtr() {
			continue
		}
		def, ok := p.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != p {
			continue
		}
		addr, ok := def.Y.(*ir.AddrExpr)
		if !ok || len(addr.Init()) != 0 {
			continue
		}
		x, ok := addr.X.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.IsClosureVar() ||
			!scalar(x.Type()) || x.Type().HasShape() || fn.Type().HasShape() {
			continue
		}
		if borrows == nil {
			borrows = make(map[*ir.Name]ir.OwnershipLocalBorrow)
		}
		borrows[p] = ir.OwnershipLocalBorrow{Def: def, Root: x}
	}
	if len(borrows) == 0 {
		return nil
	}

	// Check before lowering can replace a source use with a saved argument.
	// Capturing either name would take the borrow outside this proof.
	captured := make(map[*ir.Name]bool)
	var visit func(n, parent, grand ir.Node)
	visit = func(n, parent, grand ir.Node) {
		switch n := n.(type) {
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				captured[v.Canonical()] = true
			}
			for _, stmt := range n.Func.Body {
				visit(stmt, nil, nil)
			}
		case *ir.Name:
			if b, ok := borrows[n]; ok && !localBorrowUse(n, b.Def, parent, grand) {
				at := parent
				if at == nil {
					at = n
				}
				reject(at, "local pointer borrow requires a dereference or a direct call argument")
			}
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
			visit(child, n, parent)
			return false
		})
	}
	for _, stmt := range fn.Body {
		visit(stmt, nil, nil)
	}
	for p, b := range borrows {
		if captured[p] || captured[b.Root] {
			reject(b.Def, "local pointer borrow and its scalar root cannot be captured")
		}
	}
	return borrows
}

func localBorrowUse(p *ir.Name, def *ir.AssignStmt, parent, grand ir.Node) bool {
	switch n := parent.(type) {
	case *ir.AssignStmt:
		return n == def && n.X == p
	case *ir.Decl:
		return n.Op() == ir.ODCL && n.X == p
	case *ir.StarExpr:
		return n.X == p && (grand == nil || grand.Op() != ir.OADDR)
	case *ir.CallExpr:
		if n.GoDefer || len(n.Init()) != 0 || n.DeferAt != nil || n.RType != nil || len(n.KeepAlive) != 0 {
			return false
		}
		if d, ok := grand.(*ir.GoDeferStmt); ok && d.Call == n {
			return false
		}
		f, ok := n.Fun.(*ir.Name)
		return ok && n.Op() == ir.OCALLFUNC && f.Class == ir.PFUNC && relaySource(n) == nil
	}
	return false
}

// CheckLocalBorrows verifies the frozen source identities after loop-variable
// transformation and escape analysis. One reassignment oracle covers the body.
func CheckLocalBorrows(pkg *ir.Package) {
	for fn, borrows := range pkg.OwnershipLocalBorrows {
		var oracle ir.ReassignOracle
		oracle.Init(fn)
		for p, b := range borrows {
			addr, ok := b.Def.Y.(*ir.AddrExpr)
			if !ok || addr.X != b.Root || b.Def.X != p || p.Defn != b.Def ||
				oracle.Reassigned(p) || p.Addrtaken() || p.Esc() == ir.EscHeap ||
				b.Root.Class != ir.PAUTO || b.Root.Esc() == ir.EscHeap {
				reject(b.Def, "local pointer borrow requires a fixed stack slot")
				continue
			}
			if base.Flag.LowerM > 1 {
				base.WarnfAt(b.Def.Pos(), "ownership: verified local borrow %v of %v", p, b.Root)
			}
		}
	}
}
