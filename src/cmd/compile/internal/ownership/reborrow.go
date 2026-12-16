// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"maps"
	"math"
)

// A pointer copy can borrow instead of transferring ownership when the
// source is needed again and the copy never needs an independent owner.
// The forward checker still requires the source to be live at the copy.
// No changes to evaluation order or to the pointer representation are needed.
func (ck *checker) inferReborrows() map[*ir.Name]loan {
	fn, owners, effects := ck.fn, ck.ownerSlots, ck.effects
	type candidate struct {
		place             loan
		needed, overlap   bool
		exclusive, shared bool
		reads             map[sharedRead]bool
		first             *ir.Name // first view copied from the owner
	}
	var copies map[*ir.Name]*candidate
	for _, q := range fn.Dcl {
		if owners != nil && owners.entries[q] {
			continue
		}
		if q.Class != ir.PAUTO || q.AutoTemp() || q.Curfn != fn || q.Addrtaken() || !(pointer(q.Type()) || view(q.Type())) {
			continue
		}
		if as, ok := q.Defn.(*ir.AssignListStmt); ok && view(q.Type()) {
			if call := viewTuple(as); call != nil {
				if copies == nil {
					copies = make(map[*ir.Name]*candidate)
				}
				copies[q] = &candidate{place: whole(viewSource(call)), needed: true}
			}
			continue
		}
		def, ok := q.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != q {
			continue
		}
		if owners != nil && owners.lookups[def] != nil {
			// A lookup always goes through selection analysis. Its
			// source may change before a later use of the same name.
			continue
		}
		var place loan
		if view(q.Type()) {
			src := def.Y
			if expr, ok := src.(*ir.SliceExpr); ok {
				src = expr.X
				if root := arrayViewRoot(expr); root != nil {
					place = whole(root)
				}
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
		// Slicing takes the array's address. Its storage cannot move
		// independently of the frame, even when another view writes it.
		arrayView := p != nil && view(q.Type()) && p.Type().IsArray()
		if p == nil || p.Curfn != fn || p.AutoTemp() || p.Addrtaken() && !arrayView || p.IsClosureVar() ||
			(p.Class != ir.PAUTO && p.Class != ir.PPARAM) {
			continue
		}
		if copies == nil {
			copies = make(map[*ir.Name]*candidate)
		}
		// A projection or parameter never supplies an independent
		// owner. For an ordinary copy, prefer a move at last use.
		copies[q] = &candidate{place: place, needed: view(q.Type()) || pointerSlice(p.Type()) || p.Class == ir.PPARAM || def.Y.Op() == ir.OADDR || place.viaRelay}
	}
	if len(copies) == 0 {
		return nil
	}

	// Inspect hidden operands and captures before rewriting any source
	// statement. A retained address could survive the last visible read.
	captured := make(map[*ir.Name]bool)
	var scan func(n, parent, grand, outer ir.Node)
	scan = func(n, parent, grand, outer ir.Node) {
		switch n := n.(type) {
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				captured[v.Canonical()] = true
			}
		case *ir.Name:
			if c := copies[n]; c != nil {
				// Both q[i] and (*q)[i] dereference the array before
				// indexing it. Classify the scalar element and its use,
				// keeping the entire array borrowed through the access.
				if index, ok := grand.(*ir.IndexExpr); ok && index.X == parent && parent.Op() == ir.ODEREF {
					parent, grand = grand, outer
				}
				switch {
				case !reborrowUse(n, parent, grand):
					delete(copies, n)
				case parent != n.Defn && parent.Op() != ir.ODCL && !scalarRead(parent, grand):
					if call := readCall(n, parent); call != nil {
						c.reads = addReads(c.reads, call, n)
					} else {
						c.exclusive = true
					}
				}
			}
			return
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool { scan(child, n, parent, grand); return false })
	}
	for _, stmt := range fn.Body {
		scan(stmt, nil, nil, nil)
	}

	g := flowGraph{uses: make(map[*ir.Name][]*flowPoint), valid: true}
	if owners != nil {
		g.drops = owners.drops
	}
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

	// Resolve each projection once. The source of a short declaration
	// cannot refer to its own new binding. Header copies and projected
	// intervals all use the same coordinates as the backing allocation.
	var resolve func(*ir.Name) *candidate
	resolve = func(x *ir.Name) *candidate {
		c := copies[x]
		if c.first == nil {
			c.first = x
			if parent := c.place.root; copies[parent] != nil {
				prev := resolve(parent)
				c.first, c.place = prev.first, prev.place
			}
			if as, ok := x.Defn.(*ir.AssignStmt); ok {
				c.place = viewInterval(c.place, as.Y)
			} else {
				c.place = c.place.unknown()
			}
		}
		return c
	}
	for x, c := range copies {
		if view(x.Type()) {
			first := resolve(x).first
			if first != x {
				// A descendant keeps the first view live through its last use.
				g.uses[first] = append(g.uses[first], g.uses[x]...)
			}
		} else if src := c.place.root; view(src.Type()) && copies[src] != nil {
			c.place = c.place.relativeTo(resolve(src).place)
		}
	}

	// Scalar reads and verified read-only arguments can coexist.
	// Every other use requires exclusive access to its interval.
	// Replacing the original slot invalidates the entire generation.
	// The defining copy itself is the one permitted access to the root.
	var single map[*ir.AssignStmt]bool
	for x, uses := range g.uses {
		alias := copies[x]
		if view(x.Type()) {
			if alias != nil && alias.first == x {
				root := alias.place.root
				if g.invalidatesView(x, root) {
					if single == nil {
						single = singleViewDefs(fn)
					}
					def, _ := x.Defn.(*ir.AssignStmt)
					alias.overlap = !single[def] || !ck.saveAcrossGrowth(def, x, root)
				}
			}
			continue
		}
		check := func(p *flowPoint) {
			if alias == nil || p.def == x || alias.overlap {
				return
			}
			for _, use := range p.uses {
				if src := copies[use.root]; src != nil && src.first != nil {
					use.loan = use.loan.relativeTo(src.place)
				}
				if use.root != alias.place.root || !use.intersects(alias.place) {
					continue
				}
				if alias.exclusive || !use.read && use.call == nil {
					alias.overlap = true
					return
				}
				alias.shared = true
				if use.call != nil {
					alias.reads = addReads(alias.reads, use.call, use.root)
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
		if c.needed && !c.overlap && (c.first == nil || !copies[c.first].overlap) {
			if loans == nil {
				loans = make(map[*ir.Name]loan)
			}
			loans[q] = c.place
			if c.shared && len(c.reads) > 0 {
				if effects.required == nil {
					effects.required = make(map[sharedRead]bool)
				}
				maps.Copy(effects.required, c.reads)
			}
		}
	}
	return loans
}

// A branch may skip a view. A loop can bind the same header more
// than once, so it still requires the ordinary last-use proof.
func singleViewDefs(fn *ir.Func) map[*ir.AssignStmt]bool {
	single := make(map[*ir.AssignStmt]bool)
	var scope lexicalScope
	scope.walk(fn.Body, func(n ir.Node, block *lexicalScope) {
		if as, ok := n.(*ir.AssignStmt); ok && !block.repeated && as.Def && as.X != nil && view(as.X.Type()) {
			single[as] = true
		}
	})
	return single
}

// Keep the original generation through the common cleanup. The owner
// must live in the outer frame even when the binding is conditional.
func (c *checker) saveAcrossGrowth(def *ir.AssignStmt, x, root *ir.Name) bool {
	if root.Class != ir.PAUTO || c.promoted[root] != localSlice {
		return false
	}
	if _, ok := c.growing[root]; !ok || c.frame != nil && c.frame[root] == nil {
		return false
	}
	if !directSliceView(def, x, root) {
		return false
	}
	if c.savedViews == nil {
		c.savedViews = make(map[*ir.AssignStmt]*ir.Name)
	}
	c.savedViews[def] = root
	return true
}

// A slice grants access up to its capacity. Only a full slice
// expression can narrow the upper bound. The forward checker will
// independently compute the interval as it checks each operand.
func viewInterval(base loan, rhs ir.Node) loan {
	switch n := rhs.(type) {
	case *ir.CallExpr:
		if viewSource(n) != nil {
			v := typecheck.Target.OwnershipSummaries[directTarget(n)].View
			l, _ := projectView(base, extent{}, v)
			return l
		}
	case *ir.SliceExpr:
		width := n.Type().Elem().Size()
		if width <= 0 || base.hi < 0 {
			return base.unknown()
		}
		return base.elements(bound(n.Low, 0), bound(n.Max, (base.hi-base.lo)/width), width)
	}
	return base
}

// Translate a byte interval on a view to the original owner. An
// unprojected use observes the complete capacity of the view.
func (l loan) relativeTo(base loan) loan {
	if l.lo == 0 && l.hi == math.MaxInt64 {
		return base
	}
	r := base.elements(l.lo, l.hi, 1)
	r.ranged = r.ranged || l.ranged
	return r
}

// The forward check independently resolves the address using checker.borrow.
// Index expressions without a static interval borrow the entire slice.
func borrowSource(v ir.Node) loan {
	// A field getter evaluates only a parameter name and forms a
	// fixed address. It needs the same conflict check as an OADDR,
	// including on each incoming edge of a selection.
	if fn := fieldGetter(v); fn != nil {
		return fieldResultLoan(v.(*ir.CallExpr), fn)
	}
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
	if i, ok := addr.X.(*ir.IndexExpr); ok && i.Op() == ir.OINDEX && i.RType == nil && len(i.Index.Init()) == 0 && plain(i.Type()) {
		if x, ok := i.X.(*ir.Name); ok && view(x.Type()) && !x.IsClosureVar() {
			return whole(x).indexed(i.Index, i.Type().Size())
		}
	}
	// Stack addresses require their own scope and escape checks.
	l := fixedPlace(addr.X)
	if l.hi <= l.lo || plain(l.root.Type()) {
		return loan{}
	}
	return l
}

// Slicing a stack array inserts an implicit address operation.
func arrayViewRoot(s *ir.SliceExpr) *ir.Name {
	addr, ok := s.X.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 {
		return nil
	}
	x, ok := addr.X.(*ir.Name)
	if !ok || !x.Type().IsArray() || !plain(x.Type()) || x.IsClosureVar() || x.AutoTemp() || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
		return nil
	}
	return x
}

func reborrowUse(q *ir.Name, parent, grand ir.Node) bool {
	if view(q.Type()) {
		if spreadSource(parent, q) {
			return true
		}
		switch n := parent.(type) {
		case *ir.ConvExpr:
			// A copied snapshot does not retain its source. For calls
			// and comparisons the byte-view proof checks retention.
			return n.Op() == ir.OBYTES2STR && frameViewUse(q, n)
		case *ir.AssignStmt:
			if n.Def && n.Y == q {
				_, source := frameViewBinding(n)
				return source == q
			}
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
	case *ir.IndexExpr:
		star, ok := n.X.(*ir.StarExpr)
		return ok && star.X == q && star.Type().IsArray() && len(star.Init()) == 0 &&
			n.Op() == ir.OINDEX && scalar(n.Type()) && len(n.Init()) == 0 && n.RType == nil &&
			grand != nil && grand.Op() != ir.OADDR
	case *ir.SelectorExpr:
		return n.Op() == ir.ODOTPTR && n.X == q && scalar(n.Type()) && (grand == nil || grand.Op() != ir.OADDR)
	case *ir.StarExpr:
		if !scalar(n.Type()) {
			return false
		}
	}
	if as, ok := parent.(*ir.AssignListStmt); ok && as == q.Defn {
		return true
	}
	def, _ := q.Defn.(*ir.AssignStmt)
	return localBorrowUse(q, def, parent, grand)
}
