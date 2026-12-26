// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A pointer or slice can select a borrow from several independent owners.
// Each assignment starts a new loan. Ownership and cleanup stay with the
// sources. Every selected origin must outlive the borrowing variable.
type joinedLoan struct {
	windows      map[*ir.AssignStmt]loanWindow // exact coordinates of each borrowed source
	empty        bool                          // a use can observe the zero value of a declared slice
	window       *loanWindow                   // endpoints of a slice derived from a selector
	origins      map[ir.Node]*ir.Name          // unique source reaching a particular projection
	minimum      extent                        // bounds common to every binding, including backedges
	fixedHeaders bool                          // every possible slice source has an unchanged header
	parent       *ir.Name                      // immediate source of a direct copy
	scope        *lexicalScope
	depth        int         // checker depth at the declaration
	packet       *packetView // single binding to a record before transfer
	decl         *ir.AssignStmt
	sources      map[*ir.AssignStmt]loan
	roots        map[*ir.Name]bool
}

func joinedDeclarations(fn *ir.Func, slots *ownerSlotPlan, frame frameDefs) (map[*ir.Name]*joinedLoan, map[*ir.Name]*lexicalScope) {
	outer := new(lexicalScope)
	var candidates map[*ir.Name]*joinedLoan
	owners := make(map[*ir.Name]*lexicalScope)
	for _, param := range fn.Type().Params() {
		if x, ok := param.Nname.(*ir.Name); ok && x != nil && x.Curfn == fn && x.Class == ir.PPARAM && !x.Addrtaken() && !ir.IsBlank(x) && (pointer(x.Type()) || view(x.Type())) {
			owners[x] = outer
		}
	}
	stackSlot := func(x *ir.Name) bool {
		return x.Addrtaken() && stackPlaceRoot(x) == x
	}
	outer.walk(fn.Body, func(n ir.Node, scope *lexicalScope) {
		// A short declaration may introduce several fresh owners.
		// Only the newly declared slots outlive every following loan.
		if as, ok := n.(*ir.AssignListStmt); ok && as.Def && as.Op() == ir.OAS2 {
			pointers := pointerAssignment(as)
			for i, left := range as.Lhs {
				x, ok := left.(*ir.Name)
				if !ok || x.Defn != as || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.IsClosureVar() {
					continue
				}
				if frame[x] == as && view(x.Type()) && !x.Addrtaken() || stackSlot(x) || pointers && !x.Addrtaken() && pointer(x.Type()) && freshLoanRoot(as.Rhs[i]) {
					owners[x] = scope
				}
			}
			return
		}
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return
		}
		x, ok := as.X.(*ir.Name)
		// A verified acquisition may also initialize the allocation
		// record. Match the acquisition by identity even with extra Init statements.
		if ok && frame[x] == as && view(x.Type()) && !x.Addrtaken() {
			owners[x] = scope
			return
		}
		if !ok || !recordDecl(as, x) || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.IsClosureVar() {
			return
		}
		if x.Addrtaken() {
			if stackSlot(x) {
				owners[x] = scope
			}
			return
		}
		switch {
		case slots != nil && slots.entries[x],
			view(x.Type()) && x.Defn == as && as.Y != nil && (as.Y.Op() == ir.OMAKESLICE || as.Y.Op() == ir.OSLICELIT),
			pointerSlice(x.Type()) && emptyPointerSlice(as, x),
			pointer(x.Type()) && x.Defn == as && as.Y != nil && freshLoanRoot(as.Y):
			owners[x] = scope
			return
		}
		// A selector borrows storage. Its header can change independently
		// of the owners, so track each binding through the graph.
		selector := view(x.Type()) && scalar(x.Type().Elem()) && (as.Y == nil || copySource(as.Y) != nil)
		if !pointer(x.Type()) && !selector {
			return
		}
		if as.Y != nil && (x.Defn != as || copySource(as.Y) == nil && as.Y.Op() != ir.OADDR && as.Y.Op() != ir.OINDEX && fieldGetter(as.Y) == nil) {
			return
		}
		if candidates == nil {
			candidates = make(map[*ir.Name]*joinedLoan)
		}
		candidates[x] = &joinedLoan{scope: scope, decl: as, sources: make(map[*ir.AssignStmt]loan)}
	})
	return candidates, owners
}

func freshLoanRoot(v ir.Node) bool {
	return v.Op() == ir.ONEW || directTarget(v) != nil && relaySource(v) == nil && fieldGetter(v) == nil
}

func inferJoinedLoans(fn *ir.Func, packets map[*ir.AssignStmt]packetView, slots *ownerSlotPlan, frame frameDefs) map[*ir.Name]*joinedLoan {
	candidates, owners := joinedDeclarations(fn, slots, frame)
	if frame != nil {
		// In a fixed frame every source must have an independently
		// verified acquisition and a stable storage generation.
		for root := range owners {
			if !view(root.Type()) || root.Addrtaken() || frame[root] == nil && stackSliceDef(root) == nil {
				delete(owners, root)
			}
		}
		for x := range candidates {
			if !view(x.Type()) {
				delete(candidates, x)
			}
		}
	}
	if slots != nil {
		// A synthetic retirement always names an owner. The invalidation
		// remains visible in the graph until the checker emits the drop.
		for _, x := range slots.drops {
			delete(candidates, x)
		}
	}
	if frame == nil {
		candidates = packetLoans(fn, packets, candidates)
	}
	if len(candidates) == 0 {
		return nil
	}
	// A copied header or stack address can hide accesses through
	// another name. Track every borrower. Each binding accesses the
	// root exclusively, ending earlier loans of the same storage.
	first := make(map[*ir.Name]*ir.Name)
	var peers loanPeers
	link := func(x, y *ir.Name) {
		if peers == nil {
			peers = make(loanPeers)
		}
		peers[x] = append(peers[x], y)
		peers[y] = append(peers[y], x)
	}
	track := func(root *ir.Name, value, parent ir.Node) {
		as, ok := parent.(*ir.AssignStmt)
		var x *ir.Name
		if ok && as.Y == value {
			x, _ = as.X.(*ir.Name)
		}
		if candidates[x] == nil {
			delete(owners, root)
		} else if prev := first[root]; prev == nil {
			first[root] = x
		} else if prev != x {
			link(prev, x)
		}
	}
	addressed := make(map[*ir.Name]bool)
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		parent, grand := w.parent, w.grand
		switch x := n.(type) {
		case *ir.AddrExpr:
			if idx, ok := x.X.(*ir.IndexExpr); ok {
				if base, ok := idx.X.(*ir.Name); ok && owners[base] != nil {
					addressed[base] = true
				}
			}
			if slot := stackPlaceRoot(x.X); slot != nil && owners[slot] != nil && !transientStackUse(x, parent, grand) {
				track(slot, x, parent)
			}
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				delete(owners, v.Canonical())
				delete(candidates, v.Canonical())
			}
		case *ir.Name:
			if owners[x] != nil && view(x.Type()) {
				switch {
				case frame[x] != nil && parent != nil && parent.Op() == ir.OSPTR:
					// The frame audit matches the exact storage record
					// or free and rejects every other OSPTR.
				case !directSliceUse(x, parent, grand):
					if s, ok := parent.(*ir.SliceExpr); ok && copySource(s) == x {
						track(x, s, grand)
					} else {
						track(x, x, parent)
					}
				case frame[x] != nil:
					// No replacement or growth in a selected frame slot.
					if as, ok := parent.(*ir.AssignStmt); ok && as.X == x && as != frame[x] {
						delete(owners, x)
					}
				}
			}
			plan := candidates[x]
			if plan == nil {
				return false
			}
			if as, ok := parent.(*ir.AssignStmt); ok && as.X == x {
				if plan.packet != nil {
					if as != plan.decl {
						delete(candidates, x)
					}
					return false
				}
				if plan.cursorStep(as, x) || as.Y == nil && as == plan.decl {
					return false
				}
				origin := joinedSource(as.Y)
				from := copySource(as.Y)
				if src := candidates[from]; src != nil && as == plan.decl && src.packet == nil && src.scope.contains(plan.scope) {
					plan.parent = from
					if s, ok := as.Y.(*ir.SliceExpr); ok {
						window := savedWindow(s)
						plan.window = &window
					}
					plan.sources[as] = whole(from)
					return false
				}
				// An interior header borrows the whole owner. Its offsets
				// affect the bounds proof, never the cleanup identity.
				if s, ok := as.Y.(*ir.SliceExpr); ok && from != nil && view(from.Type()) {
					origin = whole(from)
					if plan.windows == nil {
						plan.windows = make(map[*ir.AssignStmt]loanWindow)
					}
					plan.windows[as] = savedWindow(s)
				}
				if !owners[origin.root].contains(plan.scope) || as != plan.decl && len(as.Init()) != 0 {
					delete(candidates, x)
				} else {
					plan.sources[as] = origin
				}
				return false
			}
			if view(x.Type()) && projectionHeader(parent) == x {
				if plan.origins == nil {
					plan.origins = make(map[ir.Node]*ir.Name)
				}
				plan.origins[parent] = nil
			}
			binding := parent
			if s, ok := parent.(*ir.SliceExpr); ok && s.X == x {
				binding = grand
			}
			if as, ok := binding.(*ir.AssignStmt); ok && copySource(as.Y) == x && as.Def {
				dst, _ := as.X.(*ir.Name)
				if child := candidates[dst]; child != nil && child.decl == as && plan.packet == nil {
					link(x, dst)
					return false
				}
			}
			if as, ok := binding.(*ir.AssignStmt); ok && plan.cursorStep(as, x) {
				return false
			}
			if !joinedUse(x, plan.decl, parent, grand) {
				delete(candidates, x)
			}
			return false
		}
		return w.children(n)
	}
	for _, stmt := range fn.Body {
		w.visit(stmt)
	}
	selected := peers.selectedSlots(candidates)
	for x, plan := range candidates {
		if plan.packet != nil {
			continue
		}
		if plan.parent != nil {
			if len(plan.sources) != 1 || candidates[plan.parent] == nil {
				delete(candidates, x)
			}
			continue
		}
		// Even a single map lookup needs a proof. No subsequent access
		// through the map is necessary to establish that it owns the slot.
		// A single store into a zero-declared slice also needs this
		// path proof: it has no defining expression for an ordinary
		// reborrow, and not every path need have executed the store.
		single := len(plan.sources) == 1 && zeroSliceLocal(x)
		if len(plan.sources) < 2 && !single && !selected[plan.sources[plan.decl].root] && !plan.borrowsEntry(slots) {
			delete(candidates, x)
			continue
		}
		plan.roots = make(map[*ir.Name]bool)
		for _, source := range plan.sources {
			plan.roots[source.root] = true
			if owners[source.root] == nil ||
				view(x.Type()) && (first[source.root] == nil || addressed[source.root]) ||
				!view(x.Type()) && view(source.root.Type()) && first[source.root] != nil {
				delete(candidates, x)
				break
			}
		}
	}
	peers.prune(candidates)
	if len(candidates) == 0 {
		return nil
	}
	tree, ok := buildLoanTree(candidates)
	if !ok {
		return nil
	}
	writes := indexOracle(fn)
	for x, plan := range candidates {
		if plan.packet == nil && plan.parent == nil && view(x.Type()) {
			plan.fixedHeaders = plan.stableSources(writes())
		}
		if !plan.fixedHeaders || len(plan.roots) < 2 {
			plan.origins = nil
		}
	}
	// Infer with provisional reads. The independent check of the
	// lowered body uses actual effects after all calls have been seen.
	graph, entry := joinedGraph(fn, candidates, func(*ir.CallExpr, *ir.Name) bool { return true })
	if !graph.valid {
		return nil
	}
	for x, plan := range candidates {
		if !plan.safe(graph.forward, entry, x, tree) {
			delete(candidates, x)
			continue
		}
		// Unreachable occurrences have no incoming source.
		for site, root := range plan.origins {
			if root == nil {
				delete(plan.origins, site)
			}
		}
	}
	peers.prune(candidates)
	return candidates
}

// Borrowers sharing a stack address or a slice header must be checked
// together. If any one is handled outside this proof, its later uses
// could be invisible to the others. Propagate that loss transitively.
type loanPeers map[*ir.Name][]*ir.Name

// Check a fixed stack borrow and a selection from the same slot
// together. Leave unrelated fixed borrows to the local analysis, which
// keeps their exact roots for receiver and argument checks.
func (peers loanPeers) selectedSlots(plans map[*ir.Name]*joinedLoan) map[*ir.Name]bool {
	if len(peers) == 0 {
		return nil
	}
	selected := make(map[*ir.Name]bool)
	for x := range peers {
		plan := plans[x]
		if plan == nil || len(plan.sources) < 2 {
			continue
		}
		for _, src := range plan.sources {
			if packageField(src.root.Type()) {
				selected[src.root] = true
			}
		}
	}
	return selected
}

func (peers loanPeers) prune(plans map[*ir.Name]*joinedLoan) {
	var work []*ir.Name
	for x := range peers {
		if plans[x] == nil {
			work = append(work, x)
		}
	}
	for len(work) != 0 {
		x := work[len(work)-1]
		work = work[:len(work)-1]
		for _, y := range peers[x] {
			if plans[y] != nil {
				delete(plans, y)
				work = append(work, y)
			}
		}
	}
}

func (plan *joinedLoan) borrowsEntry(slots *ownerSlotPlan) bool {
	if slots != nil {
		for as := range plan.sources {
			if slots.lookups[as] != nil {
				return true
			}
		}
	}
	return false
}

func joinedSource(n ir.Node) loan {
	// A binding kills the previous loan. Keep its evaluation free of
	// nested calls or dereferences through that previous generation.
	if x, ok := n.(*ir.Name); ok && view(x.Type()) && !x.IsClosureVar() {
		return whole(x)
	}
	if idx, ok := n.(*ir.IndexExpr); ok && (len(idx.Index.Init()) != 0 || idx.Index.Op() != ir.ONAME && idx.Index.Op() != ir.OLITERAL) {
		return loan{}
	}
	if slot := joinedSlot(n); slot.Root != nil {
		return stackLoan(slot)
	}
	return borrowSource(n)
}

func joinedSlot(n ir.Node) ir.OwnershipSlotBorrow {
	addr, ok := n.(*ir.AddrExpr)
	if ok && addr.Op() == ir.OADDR && len(addr.Init()) == 0 && addr.Prealloc == nil {
		if root := stackPlaceRoot(addr.X); root != nil {
			return stackRegion(addr.X, root)
		}
	}
	return ir.OwnershipSlotBorrow{}
}

// A temporary window has the same no-retention requirement as the
// full slice. Its elements are pointer-free, so a checked string result
// cannot alias them. The graph records an exclusive access to the full
// source. Keep it visible to the stability check because the bounds
// may depend on the current header.
func windowArgument(x *ir.Name, s *ir.SliceExpr, parent ir.Node) bool {
	if cp, ok := parent.(*ir.BinaryExpr); ok && cp.Op() == ir.OCOPY {
		return s.X == x && len(s.Init()) == 0 && (cp.X == s || cp.Y == s)
	}
	call, ok := parent.(*ir.CallExpr)
	if !ok || s.X != x || len(s.Init()) != 0 || !slices.Contains(call.Args, ir.Node(s)) || !localBorrowCall(s, call, nil) {
		return false
	}
	fn := staticTarget(call)
	return fn != nil && !fn.Type().IsVariadic() && (copyResults(fn.Type()) || cloneCallee(call))
}

// A copied slice header could hide an overlapping write from the flow
// graph. Account for every copy of the header. A checked synchronous
// call returning only copies cannot retain its argument. Reallocation
// via append kills the loan, even when the capacity might suffice.
func directSliceUse(x *ir.Name, parent, grand ir.Node) bool {
	switch n := parent.(type) {
	case *ir.SliceExpr:
		return windowArgument(x, n, grand)
	case *ir.Decl:
		return n.X == x
	case *ir.AssignStmt:
		return n.X == x
	case *ir.IndexExpr:
		return n.X == x
	case *ir.UnaryExpr:
		return n.Op() == ir.OLEN || n.Op() == ir.OCAP || n.Op() == ir.OCLEAR
	case *ir.BinaryExpr:
		return n.Op() == ir.OCOPY || nilOperand(n) == x
	case *ir.RangeStmt:
		return n.X == x
	case *ir.CallExpr:
		if n.Op() == ir.OAPPEND {
			as, ok := grand.(*ir.AssignStmt)
			return ok && as.X == x && as.Y == n
		}
		if _, deferred := grand.(*ir.GoDeferStmt); !deferred && !n.GoDefer {
			fn := staticTarget(n)
			return fn != nil && (copyResults(fn.Type()) || cloneCallee(n))
		}
	}
	return false
}

// A checked synchronous call with pointer-free results cannot retain
// its argument. The address still counts as an exclusive access in the
// flow graph, so it can end a selected loan but cannot hide a new one.
func transientStackUse(addr *ir.AddrExpr, parent, grand ir.Node) bool {
	call, ok := parent.(*ir.CallExpr)
	if !ok || call.IsDDD || !localBorrowCall(addr, call, grand) {
		return false
	}
	fn := staticTarget(call)
	return fn != nil && !fn.Type().IsVariadic() && plainResults(fn.Type())
}

func joinedUse(x *ir.Name, decl *ir.AssignStmt, parent, grand ir.Node) bool {
	if view(x.Type()) {
		switch n := parent.(type) {
		case *ir.SliceExpr:
			return windowArgument(x, n, grand)
		case *ir.IndexExpr:
			return n.X == x && (grand == nil || grand.Op() != ir.OADDR)
		case *ir.UnaryExpr:
			return n.Op() == ir.OLEN || n.Op() == ir.OCAP || n.Op() == ir.OCLEAR
		case *ir.RangeStmt:
			return n.X == x
		case *ir.BinaryExpr:
			return n.Op() == ir.OCOPY || nilOperand(n) == x
		case *ir.Decl, *ir.CallExpr:
		default:
			return false
		}
	}
	switch n := parent.(type) {
	case *ir.SelectorExpr:
		return n.Op() == ir.ODOTPTR && n.X == x && scalar(n.Type()) && (grand == nil || grand.Op() != ir.OADDR)
	case *ir.StarExpr:
		if !scalar(n.Type()) {
			return false
		}
	case *ir.CallExpr:
		// A variadic append copies the elements of its source before
		// returning. The destination must remain independently owned.
		if n.Op() == ir.OAPPEND && n.IsDDD && len(n.Args) == 2 && n.Args[1] == x && n.Args[0] != x && fixedSlice(x.Type()) && types.IdenticalStrict(x.Type(), n.Args[0].Type()) {
			return true
		}
		fn := staticTarget(n)
		if fn == nil || !copyResults(fn.Type()) && !cloneCallee(n) {
			return false
		}
	}
	return localBorrowUse(x, decl, parent, grand)
}

func joinedGraph(fn *ir.Func, plans map[*ir.Name]*joinedLoan, reads callReads) (*flowGraph, *flowPoint) {
	g := newForwardGraph()
	g.reads = reads
	for x, plan := range plans {
		g.uses[x] = nil
		for site := range plan.origins {
			if g.forward.events == nil {
				g.forward.events = make(map[ir.Node]*flowPoint)
			}
			g.forward.events[site] = nil
		}
		for root := range plan.roots {
			g.uses[root] = nil
		}
	}
	entry := g.guardedBody(fn, new(flowPoint))
	// A value range keeps reading its original backing array. The
	// implicit accesses at the loop head must designate that same
	// array until the range ends. An index-only range has no such
	// reads and indexFacts checks the validity of its snapshot.
	for _, stmt := range g.forward.stmt {
		if loop, ok := stmt.(*ir.RangeStmt); ok && loop.Value != nil {
			if x, ok := loop.X.(*ir.Name); ok && plans[x] != nil && writesIndices(loop.Body, x, nil) {
				g.valid = false
				break
			}
		}
	}
	return g, entry
}

func (p *flowPoint) loanAccess(place loan) (used, exclusive bool) {
	for _, use := range p.uses {
		if use.root == place.root && use.intersects(place) {
			used = true
			if !use.read {
				return true, true
			}
		}
	}
	return used, false
}

// Propagate the selected source along each edge. Distinguish a valid
// empty slice from an uninitialized or invalidated loan. Keep that path
// at a join even when another predecessor has a live owner. A conflict
// after the last use is harmless and rebinding starts a new lifetime.
// Each derived copy has its own check with the parent as its source.
// A parent assignment is an exclusive access, so it can only precede
// another use of the child if the child itself has been bound again.
func (plan *joinedLoan) safe(f *forwardFlow, entry *flowPoint, x *ir.Name, copies loanTree) bool {
	type state struct {
		source loan
		shared bool
		empty  bool
	}
	// Record projections by occurrence, since all references to a
	// variable share one Name. A second incoming source removes the
	// exact fact for this use, without affecting any other use.
	var sites map[*flowPoint][]ir.Node
	if len(plan.origins) != 0 {
		sites = make(map[*flowPoint][]ir.Node)
		for site := range plan.origins {
			p := f.events[site]
			sites[p] = append(sites[p], site)
		}
	}
	return checkFlowStates(f, entry, state{}, func(p *flowPoint, s state) (state, bool) {
		as, _ := f.stmt[p].(*ir.AssignStmt)
		if src := plan.sources[as]; src.root != nil {
			s = state{source: src}
		} else if as == plan.decl {
			s = state{empty: plan.zeroHeader(x)}
		} else {
			// A scalar read through the owner leaves a shared loan. Only
			// reads may use the selected pointer until the next definition.
			if s.source.root != nil {
				if used, exclusive := p.loanAccess(s.source); exclusive {
					s.source, s.shared = loan{}, false
				} else if used {
					s.shared = true
				}
			}
			for _, site := range sites[p] {
				if root, ok := plan.origins[site]; ok {
					if s.source.root == nil || root != nil && root != s.source.root {
						delete(plan.origins, site)
					} else {
						plan.origins[site] = s.source.root
					}
				}
			}
			for _, use := range p.uses {
				if !copies.includes(x, use.root) {
					continue
				}
				if s.empty {
					plan.empty = true
					continue
				}
				if s.source.root == nil || s.shared && !use.read {
					return s, false
				}
			}
		}
		return s, true
	})
}

// A declaration without an initializer starts with Go's nil header.
// A conflicting write to an owner never restores this state.
func (plan *joinedLoan) zeroHeader(x *ir.Name) bool {
	as := plan.decl
	return as != nil && as.X == x && as.Y == nil && !as.Def && zeroSliceLocal(x) && recordDecl(as, x)
}

// Only a direct selection of unchanged headers can inherit the
// minimum length and capacity known at the selector's declaration.
// The selected name itself can have multiple definitions.
func (plan *joinedLoan) stableSources(writes *ir.ReassignOracle) bool {
	for as, origin := range plan.sources {
		x := origin.root
		if x == nil || as.Y != x || !view(x.Type()) || x.Addrtaken() || writes.Reassigned(x) {
			return false
		}
	}
	return len(plan.sources) != 0
}

func (c *checker) selectedExtent(plan *joinedLoan) extent {
	if plan.parent != nil {
		if s, ok := plan.decl.Y.(*ir.SliceExpr); ok {
			for _, v := range [...]ir.Node{s.Low, s.High, s.Max} {
				if v != nil {
					c.value(v)
				}
			}
			e := c.viewExtent(s)
			if !s.Bounded() {
				reject(s, "cannot prove bounds of selected slice view")
			}
			return e
		}
		// A copy takes the current header. It cannot be rebound.
		return c.extents[plan.parent]
	}
	if !plan.fixedHeaders || plan.empty {
		return extent{}
	}
	var common extent
	first := true
	for root := range plan.roots {
		if first {
			common = c.extents[root]
			first = false
		} else {
			common = common.common(c.extents[root])
		}
	}
	return common
}

// A private copy can change its own bounds without taking a new
// loan. Keep the assignment visible to both flow walks. In particular
// it invalidates older loans taken through this copy. The cursor
// verifier separately proves each change of bounds on all paths.
func (plan *joinedLoan) cursorStep(as *ir.AssignStmt, x *ir.Name) bool {
	return plan.parent != nil && !as.Def && as.X == x && prefixTarget(as) == x && cursorSource(x) == plan.parent
}

func (c *checker) bindJoined(as *ir.AssignStmt, x *ir.Name, plan *joinedLoan) {
	if plan.cursorStep(as, x) {
		if !c.advance(as, x) {
			reject(as, "cannot prove bounds of selected slice cursor")
		}
		return
	}
	if as == plan.decl {
		plan.depth = c.depth
		if view(x.Type()) && plan.packet == nil {
			plan.minimum = c.selectedExtent(plan)
			c.setExtent(x, plan.minimum)
		}
		// The borrow has no independent storage. Calls and writes
		// through it affect every parameter that it can designate.
		for root := range plan.roots {
			if root.Class == ir.PPARAM {
				if c.effects.joined == nil {
					c.effects.joined = make(map[*ir.Name][]*ir.Name)
				}
				c.effects.joined[x] = append(c.effects.joined[x], root)
			}
		}
		c.borrowRoots[x] = x
		c.bindings = append(c.bindings, x)
		if as.Y == nil {
			return
		}
	} else if view(x.Type()) {
		// A guard may have strengthened the previous header. Retain
		// only bounds valid for every possible incoming generation.
		if !c.resliced[x] || shorterHeader(as) != x {
			reject(as, "untracked change to borrowed slice header")
			return
		}
		c.setExtent(x, plan.minimum)
	}
	origin := plan.sources[as]
	if v := plan.packet; v != nil {
		s, ok := as.Y.(*ir.SliceExpr)
		if !ok || c.packetSlices[as] != *v || !v.borrowed() || v.input != nil && !c.packetReady(*v) || c.live[v.owner] <= 0 || !v.valid(s) {
			reject(as, "invalid record backing array borrow")
			return
		}
		delete(c.packetSlices, as)
		c.setExtent(x, c.viewExtent(s))
	}
	if origin.root != nil && pointerSlice(origin.root.Type()) && c.rangeBorrows(origin.root) {
		reject(as, "indexed borrow overlaps a live range value")
		return
	}
	// Check the lifetime again against the actual cleanup stack. Plain
	// stack locals have no cleanup slot and rely on lexical containment.
	if c.live[origin.root] > plan.depth {
		reject(as, "selected owner leaves scope before the borrow")
		return
	}
	if origin.root == nil || c.borrowRoots[x] != x || c.borrowRoots[origin.root] != plan.parent {
		reject(as, "invalid source for joined borrow")
		return
	}
	if slot, ok := c.localBorrows[x].Slots[as]; ok {
		if stackLoan(slot) != origin || !c.localProjection(as.Y, slot) {
			reject(as, "invalid stack region for joined borrow")
		}
		return
	}
	if plan.parent != nil {
		if copySource(as.Y) != plan.parent || c.borrow(plan.parent) != origin {
			reject(as, "invalid copy of a joined borrow")
		}
		return
	}
	if _, ok := plan.windows[as]; ok {
		s, ok := as.Y.(*ir.SliceExpr)
		if !ok || c.borrow(s).root != origin.root || !plan.validSource(as, origin) {
			reject(as, "cannot prove bounds or origin of selected window")
		}
		return
	}
	if c.borrow(as.Y) != origin {
		reject(as, "invalid source for joined borrow")
		return
	}
}
