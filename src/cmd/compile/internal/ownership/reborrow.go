// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A pointer copy can borrow instead of transferring ownership when the
// source is needed again and the copy never needs an independent owner.
// The forward checker still requires the source to be live at the copy.
// No changes to evaluation order or to the pointer representation are needed.
func inferReborrows(fn *ir.Func, maps *ownerMapPlan) map[*ir.Name]loan {
	type candidate struct {
		place           loan
		needed, overlap bool
		exclusive       bool
	}
	var copies map[*ir.Name]*candidate
	for _, q := range fn.Dcl {
		if maps != nil && maps.entries[q] {
			continue
		}
		if q.Class != ir.PAUTO || q.AutoTemp() || q.Curfn != fn || q.Addrtaken() || !(pointer(q.Type()) || view(q.Type())) {
			continue
		}
		def, ok := q.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != q {
			continue
		}
		var place loan
		if view(q.Type()) {
			src := def.Y
			if expr, ok := src.(*ir.SliceExpr); ok {
				src = expr.X
			}
			if call, ok := src.(*ir.CallExpr); ok {
				if x := viewSource(call); x != nil {
					src = x
				}
			}
			if root, ok := src.(*ir.Name); ok && view(root.Type()) {
				place = whole(root)
			}
		} else {
			place = borrowSource(def.Y)
		}
		p := place.root
		if p == nil || p.Curfn != fn || p.AutoTemp() || p.Addrtaken() || p.IsClosureVar() ||
			(p.Class != ir.PAUTO && p.Class != ir.PPARAM) {
			continue
		}
		if copies == nil {
			copies = make(map[*ir.Name]*candidate)
		}
		// A projection or parameter never supplies an independent
		// owner. For an ordinary copy, prefer a move at last use.
		copies[q] = &candidate{place: place, needed: view(q.Type()) || pointerSlice(p.Type()) || p.Class == ir.PPARAM || def.Y.Op() == ir.OADDR}
	}
	if len(copies) == 0 {
		return nil
	}

	// Inspect hidden operands and captures before rewriting any source
	// statement. A retained address could survive the last visible read.
	captured := make(map[*ir.Name]bool)
	var scan func(n, parent, grand ir.Node)
	scan = func(n, parent, grand ir.Node) {
		switch n := n.(type) {
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				captured[v.Canonical()] = true
			}
		case *ir.Name:
			if c := copies[n]; c != nil {
				switch {
				case !reborrowUse(n, parent, grand):
					delete(copies, n)
				case parent != n.Defn && parent.Op() != ir.ODCL && !scalarRead(parent, grand):
					c.exclusive = true
				}
			}
			return
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool { scan(child, n, parent); return false })
	}
	for _, stmt := range fn.Body {
		scan(stmt, nil, nil)
	}

	g := flowGraph{uses: make(map[*ir.Name][]*flowPoint), valid: true}
	for q, copy := range copies {
		p := copy.place.root
		if captured[q] || captured[p] {
			delete(copies, q)
			continue
		}
		g.uses[q], g.uses[p] = nil, nil
	}
	if len(copies) == 0 {
		return nil
	}
	g.list(fn.Body, nil, flowTargets{})
	if !g.valid {
		return nil
	}

	// A scalar read can coexist with a loan used only for scalar
	// reads. Any other use requires exclusive access to its interval.
	// Replacing the original slot invalidates the entire generation.
	// The defining copy itself is the one permitted access to the root.
	for x, uses := range g.uses {
		alias := copies[x]
		if view(x.Type()) {
			if alias != nil {
				alias.overlap = g.invalidatesView(x, alias.place.root)
			}
			continue
		}
		check := func(p *flowPoint) {
			if alias == nil || p.def == x || alias.overlap {
				return
			}
			for _, use := range p.uses {
				if (alias.exclusive || !use.read) && use.root == alias.place.root && use.intersects(alias.place) {
					alias.overlap = true
					return
				}
			}
		}
		for _, p := range uses {
			check(p)
		}
		g.liveOut(x, func(p *flowPoint) {
			if dest := copies[p.def]; dest != nil && dest.place.root == x {
				dest.needed = true
			}
			check(p)
		})
	}
	var loans map[*ir.Name]loan
	for q, c := range copies {
		if c.needed && !c.overlap {
			if loans == nil {
				loans = make(map[*ir.Name]loan)
			}
			loans[q] = c.place
		}
	}
	return loans
}

// The forward check independently resolves the address using checker.borrow.
// A variable slice index borrows the whole backing array. Never treat its
// offset as stable, even if the index happens to have a constant value.
func borrowSource(v ir.Node) loan {
	if idx, ok := v.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX && idx.RType == nil && len(idx.Init()) == 0 {
		if s, ok := idx.X.(*ir.Name); ok && pointerSlice(s.Type()) && !s.IsClosureVar() {
			return pointerElementLoan(s, idx.Index)
		}
	}
	if p, ok := v.(*ir.Name); ok && pointer(p.Type()) && !p.IsClosureVar() {
		return whole(p)
	}
	addr, ok := v.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || len(addr.X.Init()) != 0 {
		return loan{}
	}
	if i, ok := addr.X.(*ir.IndexExpr); ok && i.Op() == ir.OINDEX && i.RType == nil && i.Index.Op() == ir.ONAME && plain(i.Type()) {
		if x, ok := i.X.(*ir.Name); ok && view(x.Type()) && !x.IsClosureVar() {
			return whole(x).unknown()
		}
	}
	l := scalarPlace(addr.X)
	if l.hi <= l.lo {
		return loan{}
	}
	return l
}

func reborrowUse(q *ir.Name, parent, grand ir.Node) bool {
	if view(q.Type()) {
		if spreadSource(parent, q) {
			return true
		}
		switch n := parent.(type) {
		case *ir.IndexExpr:
			if f, ok := grand.(*ir.SelectorExpr); ok && f.Op() == ir.ODOT && f.X == n && scalar(f.Type()) {
				return n.X == q && plain(n.Type())
			}
			return n.X == q && scalar(n.Type())
		case *ir.UnaryExpr:
			return n.Op() == ir.OLEN || n.Op() == ir.OCAP || n.Op() == ir.OCLEAR
		case *ir.RangeStmt:
			return n.X == q
		case *ir.SliceExpr:
			return n.X == q
		case *ir.BinaryExpr:
			return n.Op() == ir.OCOPY || (n.Op() == ir.OEQ || n.Op() == ir.ONE) && (ir.IsNil(n.X) || ir.IsNil(n.Y))
		}
	}
	switch n := parent.(type) {
	case *ir.CallExpr:
		// A checked method borrows its receiver for a synchronous
		// call. Its results cannot retain the receiver.
		if n.Op() == ir.OCALLFUNC && n.Fun.Op() == ir.OMETHEXPR && len(n.Args) > 0 && n.Args[0] == q {
			_, deferred := grand.(*ir.GoDeferStmt)
			return !deferred && !n.GoDefer && n.DeferAt == nil && n.RType == nil && len(n.Init()) == 0 && len(n.KeepAlive) == 0
		}
	case *ir.SelectorExpr:
		return n.Op() == ir.ODOTPTR && n.X == q && scalar(n.Type()) && (grand == nil || grand.Op() != ir.OADDR)
	case *ir.StarExpr:
		if !scalar(n.Type()) {
			return false
		}
	}
	return localBorrowUse(q, q.Defn.(*ir.AssignStmt), parent, grand)
}
