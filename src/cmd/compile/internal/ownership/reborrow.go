// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"maps"
	"math"
	"slices"
)

// A reborrow starts in the coordinates of its immediate source.
// A move gives the source an independent lifetime. Only a proven
// borrow can extend the chain back to an earlier owner.
type reborrow struct {
	place           loan
	needed, overlap bool
	exclusive       bool
	projection      bool // a field or element address cannot become a move
	direct          bool // a complete pointer copy from another name
	reads           map[borrowSite]bool
	first           *ir.Name  // first view copied from the owner
	parent          *reborrow // immediate source of a pointer copy
	writes          *borrowWrites
}

type borrowConflict struct {
	root *ir.Name
	at   ir.Node // nil after reporting
}

type pointerCopy struct{ source, dest *ir.Name }

// A loan may reach its owner through several pointer copies. Project
// its interval onto each earlier source once per live range. After
// q := p and r := &q.a, a last use of r keeps p.a borrowed even when
// q itself is dead. It does not keep p.b borrowed.
type loanSource struct {
	from  *reborrow
	place loan
}

func (c *reborrow) sources(path map[*ir.Name]loanSource) map[*ir.Name]loanSource {
	clear(path)
	if c == nil || c.parent == nil {
		return path
	}
	if path == nil {
		path = make(map[*ir.Name]loanSource)
	}
	l := c.place
	for c = c.parent; c != nil; c = c.parent {
		l = l.relativeTo(c.place)
		path[l.root] = loanSource{c, l}
	}
	return path
}

func (c *reborrow) conflicts(use flowAccess) bool {
	return c.exclusive || !use.read && use.call == nil
}

// observe records an overlapping access through the source of this loan.
func (c *reborrow) observe(p *flowPoint, use flowAccess) {
	if c.conflicts(use) {
		c.overlap = true
		return
	}
	if w := c.writes; w != nil {
		if w.readers == nil {
			w.readers = make(map[*flowPoint]bool)
		}
		w.readers[p] = true
	}
	if use.call != nil {
		c.reads = addBorrowSites(c.reads, use.call, use.root)
	}
}

// A pointer copy can borrow instead of transferring ownership when the
// source is needed again and the copy never needs an independent owner.
// The forward checker still requires the source to be live at the copy.
// No changes to evaluation order or to the pointer representation are needed.
func (ck *checker) inferReborrows() map[*ir.Name]loan {
	fn, owners, effects := ck.fn, ck.ownerSlots, ck.effects
	if returnsField(fn) {
		return fieldBindings(fn)
	}
	var copies map[*ir.Name]*reborrow
	for _, q := range fn.Dcl {
		// Copies of a fixed stack address are already bound to their
		// original slot. They cannot acquire or transfer ownership.
		if ck.joined[q] != nil || ck.localBorrows[q].Source != nil || owners != nil && owners.entries[q] {
			continue
		}
		if q.Class != ir.PAUTO || q.AutoTemp() || q.Curfn != fn || q.Addrtaken() || !(pointer(q.Type()) || view(q.Type())) {
			continue
		}
		if as, ok := q.Defn.(*ir.AssignListStmt); ok && view(q.Type()) {
			if call := viewTuple(as); call != nil {
				if copies == nil {
					copies = make(map[*ir.Name]*reborrow)
				}
				copies[q] = &reborrow{place: whole(viewSource(call)), needed: true}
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
			if _, root := frameViewBinding(def); root != nil {
				place = whole(root)
			} else if expr, ok := def.Y.(*ir.SliceExpr); ok {
				if root := arrayViewRoot(expr); root != nil {
					place = whole(root)
				}
			}
		} else {
			place = borrowSource(def.Y)
			if place.root == nil {
				place = ck.arrayIndices.address(def.Y)
				// A pointer into a stack slot can only be projected by
				// derivedPointer. In particular a second variable index
				// cannot turn an unrepresentable slot into a heap loan.
				if _, local := ck.localBorrows[place.root]; local {
					continue
				}
			}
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
			copies = make(map[*ir.Name]*reborrow)
		}
		// A projection or parameter never supplies an independent
		// owner. Decide on ordinary copies after checking all uses.
		projection := def.Y.Op() == ir.OADDR || place.viaRelay || lookupInput(def.Y) != nil
		copies[q] = &reborrow{
			place:      place,
			projection: projection,
			needed:     view(q.Type()) || pointerSlice(p.Type()) || p.Class == ir.PPARAM || projection,
			direct:     pointer(q.Type()) && directPointerCopy(q, p),
		}
	}
	if len(copies) == 0 {
		return nil
	}

	// Record pointer copies and projections in declaration order.
	// A short declaration can only copy an earlier binding.
	var chain []pointerCopy
	g := flowGraph{valid: true, arrayIndices: ck.arrayIndices}

	if owners != nil {
		g.drops = owners.drops
	}

	// Inspect hidden operands and captures before rewriting any source
	// statement. A retained address could survive the last visible read.
	captured := make(map[*ir.Name]bool)
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		// A synthetic retirement invalidates the slot in the flow
		// graph. It never assigns a second value to a borrower.
		if as, ok := n.(*ir.AssignStmt); ok && g.drops.slot(as) != nil {
			return false
		}
		parent, grand := w.parent, w.grand
		// Record the copy edge once. For a getter, borrowSource has
		// checked the entire chain, including hidden arguments. For
		// an address, still visit the index: a use such as len(s)
		// in a mask contributes to the lifetime of s.
		if as, ok := parent.(*ir.AssignStmt); ok && as.Def && as.Y == n && (n.Op() == ir.ONAME || n.Op() == ir.OADDR || fieldGetter(n) != nil) {
			if child, ok := as.X.(*ir.Name); ok && child.Defn == as && copies[child] != nil {
				src := copies[child].place.root
				if pointer(src.Type()) && copies[src] != nil {
					// A shared definition would splice the same stores
					// into the chain twice.
					if copies[child].parent != nil || child == src {
						g.valid = false
						return false
					}
					copies[child].parent = copies[src]
					chain = append(chain, pointerCopy{src, child})
					if addr, ok := n.(*ir.AddrExpr); ok {
						if index := arraySubscript(addr.X); index != nil {
							return w.subscript(index, addr)
						}
					}
					return false
				}
			}
		}
		// Classify the whole projection, including any fields after
		// the subscript. Inspect the subscript separately: it can
		// contain arbitrary expressions, even another use of q.
		if n.Op() == ir.ODOT || n.Op() == ir.OINDEX {
			if base, idx := scalarArrayAccess(n); idx != nil {
				if c := copies[base.root]; c != nil {
					switch {
					case parent == nil || parent.Op() == ir.OADDR:
						delete(copies, base.root)
					case scalarStore(n, parent):
						g.recordStore(parent, c)
					case !scalarRead(n, parent):
						c.exclusive = true
					}
					return w.subscript(idx, n)
				}
			}
		}
		switch n := n.(type) {
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				captured[v.Canonical()] = true
			}
		case *ir.Name:
			if c := copies[n]; c != nil {
				switch {
				case !w.reborrowUse(n):
					delete(copies, n)
				case parent != n.Defn && parent.Op() != ir.ODCL && !scalarRead(parent, grand):
					if call := immediateCall(n, parent); call != nil {
						g.recordCall(call, n, c)
					} else if pointer(n.Type()) && scalarStore(parent, grand) {
						g.recordStore(grand, c)
					} else {
						c.exclusive = true
					}
				}
			}
			return false
		}
		return w.children(n)
	}
	for _, stmt := range fn.Body {
		w.visit(stmt)
	}

	if !g.valid {
		return nil
	}
	g.uses = make(map[*ir.Name][]*flowPoint)
	for q, copy := range copies {
		p := copy.place.root
		if captured[q] || captured[p] {
			delete(copies, q)
			continue
		}
		g.uses[q], g.uses[p] = nil, nil
		// A projection cannot fall back to a move. Keep its conflicting
		// statement for the diagnostic if the forward check rejects it.
		if g.sites == nil && copy.projection {
			g.sites = make(map[*flowPoint]ir.Node)
		}
	}
	// Propagate escapes and writes towards each source before solving
	// liveness. A second child can rule out a previously eligible parent,
	// so refresh the parent links after this pass.
	for _, edge := range slices.Backward(chain) {
		src, dst := copies[edge.source], copies[edge.dest]
		if dst == nil {
			delete(copies, edge.source)
		} else if src != nil {
			src.exclusive = src.exclusive || dst.exclusive
			if w := dst.writes; w != nil {
				src.addStores(w.first, w.last)
			}
		}
	}
	for _, edge := range chain {
		if dst := copies[edge.dest]; dst != nil {
			dst.parent = copies[edge.source]
		}
	}
	if len(copies) == 0 {
		return nil
	}
	if len(g.calls) != 0 || len(g.stores) != 0 {
		g.branches = make(map[*flowPoint][]*flowPoint)
	}
	g.list(fn.Body, nil, flowTargets{})
	if !g.valid {
		return nil
	}

	// Resolve each projection once. The source of a short declaration
	// cannot refer to its own new binding. Header copies and projected
	// intervals all use the same coordinates as the backing allocation.
	var resolve func(*ir.Name) *reborrow
	resolve = func(x *ir.Name) *reborrow {
		c := copies[x]
		if c.first == nil {
			c.first = x
			if parent := c.place.root; copies[parent] != nil {
				prev := resolve(parent)
				c.first, c.place = prev.first, prev.place
			}
			if as, ok := x.Defn.(*ir.AssignStmt); ok {
				c.place = viewInterval(c.place, as.Y)
				// An advancing header can point anywhere in its original
				// interval. Projections through any copy must reserve it all.
				c.place = ck.savedInterval(c.place, x)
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
	var bindings map[*ir.AssignStmt]bool
	var path map[*ir.Name]loanSource
	var shared sharedCopies
	projections := liveProjections{chain: chain, copies: copies}
	for x, uses := range g.uses {
		alias := copies[x]
		if view(x.Type()) {
			if alias != nil && alias.first == x {
				root := alias.place.root
				if g.invalidatesView(x, root) {
					if bindings == nil {
						bindings = viewBindings(fn)
					}
					def, _ := x.Defn.(*ir.AssignStmt)
					repeated, ok := bindings[def]
					alias.overlap = !ok || !ck.saveAcrossGrowth(def, x, root, repeated)
				}
			}
			continue
		}
		// The lifetime of each copy must fit inside the lifetime of
		// every loan that supplied it. Check the same flow point
		// against each source without copying sets of live points.
		path = alias.sources(path)
		check := func(p *flowPoint) {
			if alias == nil || p.def == x {
				return
			}
			for _, use := range p.uses {
				if use.root == x {
					continue
				}
				if src := copies[use.root]; src != nil && src.first != nil {
					use.loan = use.loan.relativeTo(src.place)
				}
				// A descendant can keep its parent live across the
				// start of a new loan, just as a direct read can.
				src := loanSource{alias, alias.place}
				if use.root != alias.place.root {
					var ok bool
					if src, ok = path[use.root]; !ok {
						continue
					}
				}
				if p.def != nil && len(p.uses) == 1 {
					if b := copies[p.def]; src.from.sibling(b) {
						shared.observe(src.from, b, projections.separate(&g, x, p, src.place))
						continue
					}
				}
				// A descendant may already have ruled out the borrow.
				// Still find the same direct conflict in any map order.
				report := src.from == alias && alias.projection && g.sites[p] != nil && ck.conflicts[x].at == nil
				if src.from.overlap && !report || !use.intersects(src.place) || projections.disjoint(&g, x, p, src.place, use.loan) {
					continue
				}
				if report && alias.conflicts(use) {
					if ck.conflicts == nil {
						ck.conflicts = make(map[*ir.Name]borrowConflict)
					}
					ck.conflicts[x] = borrowConflict{alias.place.root, g.sites[p]}
				}
				if !src.from.overlap {
					src.from.observe(p, use)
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
	paths := borrowPaths{branches: g.branches}
	for x, c := range copies {
		if c.writes != nil && !c.overlap {
			c.overlap = paths.conflict(x, c)
		}
	}

	shared.resolve()

	// If every use of a copy is a borrow, keep an immutable factory
	// result in its original slot even at the last direct use. This
	// gives all copies the same cleanup obligation. A consuming use
	// has already removed the copy and its ancestors from the graph.
	writes := indexOracle(fn)
	for q, copy := range copies {
		if copy.needed || copy.overlap || !copy.direct {
			continue
		}
		p := copy.place.root
		if as, ok := p.Defn.(*ir.AssignStmt); ok && ck.frame[p] == nil && ck.independentSlot(p) && ck.localFactory(as) && !writes().Reassigned(p) && !writes().Reassigned(q) {
			copy.needed = true
		}
	}

	// Decide each source before its copies. A child of a borrow cannot
	// move the allocation. It inherits the source interval.
	// Each ancestor already accounted for calls through its children.
	// A child of a move starts at the new owner instead.
	for _, edge := range chain {
		src, dst := copies[edge.source], copies[edge.dest]
		if src != nil && dst != nil && src.needed && !src.overlap {
			dst.needed = true
			dst.place = dst.place.relativeTo(src.place)
		}
	}
	var loans map[*ir.Name]loan
	for q, c := range copies {
		if c.needed && !c.overlap && (c.first == nil || !copies[c.first].overlap) {
			if loans == nil {
				loans = make(map[*ir.Name]loan)
			}
			loans[q] = c.place
			if len(c.reads) > 0 {
				if effects.required == nil {
					effects.required = make(map[borrowSite]bool)
				}
				maps.Copy(effects.required, c.reads)
			}
		}
	}
	return loans
}

// Only a binding in a statement list has an edge on which to save the
// allocation. A loop can traverse this edge with a previous save pending.
func viewBindings(fn *ir.Func) map[*ir.AssignStmt]bool {
	bindings := make(map[*ir.AssignStmt]bool)
	var scope lexicalScope
	scope.walk(fn.Body, func(n ir.Node, block *lexicalScope) {
		if as, ok := n.(*ir.AssignStmt); ok && as.Def && as.X != nil && view(as.X.Type()) {
			bindings[as] = block.repeated
		}
	})
	return bindings
}

// Keep the original generation through the common cleanup. The owner
// must live in the outer frame even when the binding is conditional.
func (c *checker) saveAcrossGrowth(def *ir.AssignStmt, x, root *ir.Name, repeated bool) bool {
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
	if repeated {
		if c.loopViews == nil {
			c.loopViews = make(map[*ir.Name]*ir.Name)
		}
		// Reserve one release slot when the owner is initialized.
		// validViewFlow checks each reader before allowing reuse.
		c.loopViews[root] = nil
	}
	return true
}

// Retain the storage identity when a header moves. A projection of a
// parameter can predate or follow an advance, including on a backedge.
// Comparing its saved offset to a later offset would be unsound. Local
// cursors already have a fixed parent interval to reserve instead.
func (c *checker) savedInterval(l loan, dst *ir.Name) loan {
	if l.root != nil && l.root.Class == ir.PPARAM && c.resliced[l.root] {
		l = l.unknown()
	}
	l.ranged = l.ranged || c.resliced[dst]
	return l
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
	if !base.ranged && r.hi >= 0 {
		r.OwnershipPattern = l.OwnershipPattern
	}
	r.ranged = r.ranged || l.ranged
	r.viaRelay = r.viaRelay || l.viaRelay
	return r
}

// A bounded array subscript can borrow any one element of the
// proven interval. Keep the entire interval reserved for the life
// of the resulting pointer. The forward check recomputes the range
// and still verifies that the base is live at the binding.
func (facts arrayFacts) address(v ir.Node) loan {
	addr, ok := v.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.Prealloc != nil {
		return loan{}
	}
	l, idx := facts.element(addr.X)
	if idx == nil || !stableOffset(idx.Index) || l.hi <= l.lo {
		return loan{}
	}
	return l
}

// The forward check independently resolves the address using checker.borrow.
// Index expressions without a static interval borrow the entire slice.
func borrowSource(v ir.Node) loan {
	if root := lookupInput(v); root != nil {
		return whole(root).unknown()
	}
	// A field getter evaluates only a parameter name and forms a
	// fixed address. It needs the same conflict check as an OADDR,
	// including on each incoming edge of a selection.
	if fn := fieldGetter(v); fn != nil {
		return fieldResultLoan(v.(*ir.CallExpr), nil)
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

func (w *nodeWalk) reborrowUse(q *ir.Name) bool {
	parent, grand := w.parent, w.grand
	if view(q.Type()) {
		if spreadSource(parent, q) {
			return true
		}
		switch n := parent.(type) {
		case *ir.ReturnStmt:
			return returnedView(q) || returnsOwnedSlice(q.Curfn) && slices.Contains(n.Results, ir.Node(q)) && sliceTransferOwner(q) != q
		case *ir.SendStmt:
			return n.Value == q && fixedSlice(n.Chan.Type().Elem()) && frameScheduler(q.Curfn) && sliceTransferOwner(q) != q
		case *ir.ConvExpr:
			if n.Op() == ir.OCONVNOP {
				switch use := grand.(type) {
				case *ir.AssignStmt:
					_, source := frameViewBinding(use)
					return use.Y == n && source == q
				case *ir.CallExpr:
					return convertedView(n) == q && localBorrowCall(n, use, w.outer) &&
						frameBorrowArg(use, n) && plainResults(use.Fun.Type())
				}
			}
			// A copied snapshot does not retain its source. For calls
			// and comparisons the byte-view proof checks retention.
			return ir.StringSnapshotSource(n) && frameViewUse(q, n)
		case *ir.AssignStmt:
			if n.X == q && viewCursorStep(n, q) != nil {
				return true
			}
			if n.Y == q && sliceStoreSource(n) != nil && sliceTransferOwner(q) != q {
				return true
			}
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
	if def != nil && pointer(q.Type()) {
		if parent != nil && parent.Op() == ir.ORETURN && elementLookup(q.Curfn) && lookupElement(q.Curfn, q) != nil {
			return true
		}
		if nilOperand(parent) == q && lookupInput(def.Y) != nil {
			return true
		}
	}
	return localBorrowUse(q, def, parent, grand)
}
