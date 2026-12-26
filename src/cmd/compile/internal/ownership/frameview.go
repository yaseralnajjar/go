// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A view has no release obligation. Its only definition copies a live
// slice header, adjusts the bounds or takes the address of one element.
// Return the immediate source so every link can be checked separately.
func frameViewBinding(as *ir.AssignStmt) (dst, root *ir.Name) {
	if !as.Def || as.Y == nil || len(as.Y.Init()) != 0 {
		return nil, nil
	}
	dst, ok := as.X.(*ir.Name)
	if !ok || dst.Defn != as || dst.Class != ir.PAUTO || dst.AutoTemp() || dst.Addrtaken() || dst.IsClosureVar() {
		return nil, nil
	}
	if bufferRecord(dst.Type()) {
		v, _, src := bufferBinding(as)
		return v, src
	}
	if pointer(dst.Type()) {
		if src := lookupInput(as.Y); src != nil && src.Curfn == dst.Curfn && types.Identical(as.Y.Type(), dst.Type()) {
			return dst, src
		}
		addr, ok := as.Y.(*ir.AddrExpr)
		if !ok || addr.Op() != ir.OADDR {
			return nil, nil
		}
		idx, ok := addr.X.(*ir.IndexExpr)
		if !ok || idx.Op() != ir.OINDEX || !scalar(idx.Type()) || len(idx.Init()) != 0 {
			return nil, nil
		}
		root, ok := idx.X.(*ir.Name)
		if !ok || !view(root.Type()) || root.Curfn != dst.Curfn {
			return nil, nil
		}
		return dst, root
	}
	if !view(dst.Type()) {
		return nil, nil
	}
	switch v := as.Y.(type) {
	case *ir.Name:
		root = v
	case *ir.ConvExpr:
		if !types.Identical(v.Type(), dst.Type()) {
			return nil, nil
		}
		root = convertedView(v)
	case *ir.SliceExpr:
		root, _ = v.X.(*ir.Name)
	case *ir.CallExpr:
		// The call audit separately verifies the exact callee, source,
		// destination and projected bounds recorded by the front end.
		root = viewSource(v)
	}
	if root == nil || !view(root.Type()) || root.Curfn != dst.Curfn || root == dst {
		return nil, nil
	}
	return dst, root
}

// A change of slice name copies the header. Require a single named
// source so the generation proof sees the entire loan.
func convertedView(v *ir.ConvExpr) *ir.Name {
	if v.Op() != ir.OCONVNOP || len(v.Init()) != 0 || v.TypeWord != nil || v.SrcRType != nil ||
		v.ElemRType != nil || v.ElemElemRType != nil || !view(v.Type()) {
		return nil
	}
	x, ok := v.X.(*ir.Name)
	if !ok || !view(x.Type()) || !types.Identical(x.Type().Elem(), v.Type().Elem()) {
		return nil
	}
	return x
}

// A parameter's backing storage is already borrowed for this call.
// Its original header must be the only one reaching a projection.
func borrowedSliceParam(x *ir.Name) bool {
	return x.Class == ir.PPARAM && view(x.Type()) && !x.Addrtaken() && !x.IsClosureVar() && !ir.Reassigned(x)
}

// Unlike an immutable header, an advancing input can lend its storage
// but no fixed offset relative to the original start. After lowering
// require the cursor whose complete write set the cursor audit checks.
func borrowedStorage(x *ir.Name, lowered bool) bool {
	if x.Class != ir.PPARAM || !cursorHeader(x) {
		return false
	}
	if !ir.Reassigned(x) {
		return true
	}
	if lowered {
		return typecheck.Target.OwnershipCursors[x.Curfn][x].Source == x
	}
	return preservesStorage(x, false)
}

// A zero-declared slice has no defining expression. Its first append
// can acquire storage. The frame must also prove the initial empty
// record and follow each generation through the last use of the view.
func zeroSliceLocal(x *ir.Name) bool {
	return x.Class == ir.PAUTO && view(x.Type()) && x.Defn == nil && !x.Addrtaken() && !x.IsClosureVar()
}

func (a *fixedAudit) zeroSliceDecl(as *ir.AssignStmt, x *ir.Name) bool {
	if as.X != x || as.Y != nil || as.Def || !zeroSliceLocal(x) {
		return false
	}
	record := a.storage[x]
	zero := a.records[record]
	if record == nil || zero == nil || zero.Def || zero.X != record || zero.Y != nil || len(zero.Init()) != 0 {
		return false
	}
	init := as.Init()
	if len(init) == 2 {
		d, ok := init[0].(*ir.Decl)
		if !ok || d.X != x || len(d.Init()) != 0 {
			return false
		}
		init = init[1:]
	}
	return len(init) == 1 && init[0] == zero
}

// A private slice starts empty or with storage on the stack. Its
// backing record, when present, owns only subsequent growth.
func privateSliceDecl(as *ir.AssignStmt, x *ir.Name) bool {
	if as.X != x || x.Class != ir.PAUTO || x.Addrtaken() || x.IsClosureVar() || !view(x.Type()) {
		return false
	}
	if as.Y == nil {
		return !as.Def && x.Defn == nil
	}
	if x.Defn != as || !as.Def || len(as.Y.Init()) != 0 {
		return false
	}
	switch v := as.Y.(type) {
	case *ir.MakeExpr:
		_, ok := constantMake(v)
		return ok && !ownedMake(v)
	case *ir.CompLitExpr:
		return v.Op() == ir.OSLICELIT && v.Prealloc == nil
	}
	return nilSlice(as.Y)
}

// A private header with an explicit immutable initializer has the
// lifetime of its declaration. A typed nil can be the source of a
// returned view, but supplies no storage to operations needing an array.
func immutableSliceDef(x *ir.Name) *ir.AssignStmt {
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || as.Y == nil || !privateSliceDecl(as, x) || ir.Reassigned(x) {
		return nil
	}
	return as
}

func stackSliceDef(x *ir.Name) *ir.AssignStmt {
	as := immutableSliceDef(x)
	if as == nil || nilSlice(as.Y) {
		return nil
	}
	return as
}

// Each projection borrows its immediate source, but only the first
// view takes a snapshot of the owner's current storage generation.
type viewBinding struct {
	source, first, owner *ir.Name
}

// Allow an empty header only where the original flow analysis saw it.
// A deleted assignment must never turn a previously nonempty loan into
// a valid nil slice after bounds checks have been removed.
func recordSelections(pkg *ir.Package, fn *ir.Func, plans map[*ir.Name]*joinedLoan) {
	var saved map[*ir.Name]ir.OwnershipSelection
	for x, plan := range plans {
		if !plan.empty && len(plan.windows) == 0 {
			continue
		}
		sources := make(map[*ir.AssignStmt]ir.Node, len(plan.sources))
		for as := range plan.sources {
			source := as.Y
			if _, ok := source.(*ir.SliceExpr); ok {
				source = ir.Copy(source)
			}
			sources[as] = source
		}
		if saved == nil {
			saved = make(map[*ir.Name]ir.OwnershipSelection)
		}
		saved[x] = ir.OwnershipSelection{Decl: plan.decl, Empty: plan.empty, Sources: sources}
	}
	if saved != nil {
		if pkg.OwnershipSelections == nil {
			pkg.OwnershipSelections = make(map[*ir.Func]map[*ir.Name]ir.OwnershipSelection)
		}
		pkg.OwnershipSelections[fn] = saved
	}
}

func (plan *joinedLoan) matchesSelection(saved ir.OwnershipSelection) bool {
	if saved.Decl == nil {
		return !plan.empty && len(plan.windows) == 0
	}
	if plan.decl != saved.Decl || plan.empty != saved.Empty || len(plan.sources) != len(saved.Sources) {
		return false
	}
	for as := range plan.sources {
		old := saved.Sources[as]
		if window, ok := old.(*ir.SliceExpr); ok {
			if !sameProjection(as.Y, window) {
				return false
			}
		} else if old == nil || old != as.Y {
			return false
		}
	}
	return true
}

// Reconstruct selections from the certified acquisitions after escape
// analysis. Require the backward proof without assuming that any call
// is read-only. The use audit also checks for a release before the
// selector's last use, which lexical containment alone cannot detect.
func (a *fixedAudit) findSelections(fn *ir.Func, saved map[*ir.Name]ir.OwnershipSelection) {
	frame := make(frameDefs)
	for p, owner := range a.owners {
		if view(p.Type()) {
			frame[p] = owner.def
		}
	}
	if len(frame) == 0 {
		return
	}
	plans := inferJoinedLoans(fn, nil, nil, frame)
	for x := range saved {
		if plans[x] == nil {
			a.fail(x, "missing slice selection")
			return
		}
	}
	for x, plan := range plans {
		if !plan.matchesSelection(saved[x]) {
			a.fail(x, "changed slice selection")
			return
		}
	}
	if len(plans) > 0 && verifyJoinedLoans(fn, plans, func(*ir.CallExpr, *ir.Name) bool { return false }) {
		a.selections = plans
	}
}

// Rediscover the bindings from lowered declarations in source order.
// No result from backward liveness is used to determine the owner.
func (a *fixedAudit) findViews(fn *ir.Func) {
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch as := n.(type) {
		case *ir.AssignStmt:
			if dst, src := frameViewBinding(as); src != nil && a.selections[dst] == nil {
				if bufferRecord(dst.Type()) {
					if a.owners[src].def == nil {
						return
					}
					_, field, _ := bufferBinding(as)
					if a.bufferFields == nil {
						a.bufferFields = make(map[*ir.StructKeyExpr]*ir.Name)
					}
					a.bufferFields[field] = src
				}
				a.addView(dst, src)
			}
		case *ir.AssignListStmt:
			if call := viewTuple(as); call != nil {
				for _, v := range as.Lhs {
					if p := tupleView(v); p != nil {
						a.addView(p, viewSource(call))
					}
				}
			}
		}
	})
}

func (a *fixedAudit) addView(dst, src *ir.Name) {
	b := viewBinding{src, dst, src}
	if parent, ok := a.views[src]; ok {
		b.first, b.owner = parent.first, parent.owner
	} else if a.owners[src].def == nil && a.storage[src] == nil {
		if a.defined == nil || !view(dst.Type()) {
			return
		}
		if borrowedStorage(src, true) {
			a.defined[src] = true
		} else {
			def := immutableSliceDef(src)
			if def == nil || !nilSlice(def.Y) && def.Y.Esc() != ir.EscNone {
				return
			}
			if a.localSlices == nil {
				a.localSlices = make(map[*ir.Name]*ir.AssignStmt)
			}
			a.localSlices[src] = def
		}
	}
	if a.views == nil {
		a.views = make(map[*ir.Name]viewBinding)
	}
	a.views[dst] = b
}

func (a *fixedAudit) viewSource(n, parent ir.Node) bool {
	if k, ok := parent.(*ir.StructKeyExpr); ok {
		return k.Value == n && a.bufferFields[k] != nil && a.bufferFields[k] == n
	}
	as, ok := parent.(*ir.AssignStmt)
	if !ok {
		return false
	}
	if x, ok := as.X.(*ir.Name); ok && !as.Def && a.views[x].source != nil && (n == x || n == as.Y) {
		cursor := typecheck.Target.OwnershipCursors[a.viewCaller][x]
		return cursor.Source == a.views[x].source && validCursorStep(x, as, cursor.Steps[as])
	}
	if as.Y != n {
		return false
	}
	if x, ok := as.X.(*ir.Name); ok && a.selections[x] != nil {
		plan := a.selections[x]
		return plan.sources[as].root != nil && plan.validSource(as, plan.sources[as])
	}
	p, root := frameViewBinding(as)
	return root != nil && a.views[p].source == root
}

// Ordinary local slices start with stack storage or a nil header.
// Fixed allocation frames perform this audit later, after escape analysis.
func (c *checker) verifyGrowingViews() {
	a := fixedAudit{storage: c.growing, saves: typecheck.Target.OwnershipSliceSaves[c.fn]}
	a.findViews(c.fn)
	for x, l := range c.reborrows {
		if view(x.Type()) && c.growing[l.root] != nil && a.views[x].owner != l.root {
			reject(x, "slice view lost its backing owner")
			return
		}
	}
	a.verifyViews(c.fn)
	if a.problem != "" {
		reject(a.at, a.problem)
	}
}

func (a *fixedAudit) verifyViews(fn *ir.Func) {
	if len(a.views) == 0 && len(a.transfers) == 0 || a.problem != "" {
		return
	}
	g := newForwardGraph()
	f := g.forward
	for v := range a.views {
		g.uses[v] = nil
	}
	if len(a.transfers) != 0 {
		for _, x := range a.transfers {
			g.uses[x] = nil
		}
		for v := range a.selections {
			g.uses[v] = nil
		}
	}
	entry := g.guardedBody(fn, nil)
	if !g.valid {
		a.fail(fn, "unknown control flow for slice view")
		return
	}
	if len(a.transfers) != 0 {
		a.verifyTransfers(g)
		if a.problem != "" {
			return
		}
	}
	for v, b := range a.views {
		if a.statements != nil && a.statements[v.Defn] == nil {
			a.fail(v, "missing view declaration")
			return
		}
		if !a.validViewFlow(f, entry, v, b) {
			a.fail(v, "slice view used outside its backing allocation lifetime")
			return
		}
	}
}

// A transfer invalidates the owner on both outcomes of the exchange.
// A cancelled send can recover storage for cleanup, never for user code.
// The forward view check below invalidates all projections at that same
// point. A selector can refer to several owners, so count each of its
// uses against every possible origin.
func (a *fixedAudit) verifyTransfers(g *flowGraph) {
	var moved, replaced ir.NameSet
	for site, x := range a.transfers {
		if a.stackGrowth.Has(x) {
			a.fail(site, "transfer may expose stack storage")
			return
		}
		moved.Add(x)
		if as, ok := site.(*ir.AssignStmt); ok && sliceMoveCall(as) != nil {
			dst := as.X.(*ir.Name)
			if a.stackGrowth.Has(dst) {
				a.fail(site, "replacement may expose stack storage")
				return
			}
			replaced.Add(dst)
		}
	}
	for _, b := range a.saves {
		if replaced.Has(b.Owner) {
			a.fail(b.Owner, "replacement of retained storage")
			return
		}
		if moved.Has(b.Owner) {
			a.fail(b.Owner, "transfer of a retained slice")
			return
		}
	}
	for v, selection := range a.selections {
		for root := range selection.roots {
			if replaced.Has(root) {
				a.fail(root, "replacement through a joined borrow")
				return
			}
			if moved.Has(root) {
				g.uses[root] = append(g.uses[root], g.uses[v]...)
			}
		}
	}
	for x := range moved {
		if site := g.liveTransfer(x, a.owners[x].def, a.transfers); site != nil {
			a.fail(site, "owner remains live after transfer")
			return
		}
	}
}

// Follow each possible storage generation forward. A view of the
// original stack buffer survives later growth, even if the view is
// resliced after that growth. A heap-backed view requires a saved
// record for its original generation.
// Read the append operands before invalidating the old allocation.
func (a *fixedAudit) validViewFlow(f *forwardFlow, entry *flowPoint, v *ir.Name, b viewBinding) bool {
	type state struct {
		dynamic  bool // owner may have acquired replaceable storage
		stable   bool // first view refers to stack or retained storage
		grew     bool // append may have separated the first view from the owner
		released bool // an earlier cleanup retired this owner
		live     bool
	}
	save := a.saves[b.first]
	startsDynamic := a.owners[b.owner].def != nil
	return checkFlowStates(f, entry, state{dynamic: startsDynamic}, func(p *flowPoint, s state) (state, bool) {
		if !s.live && !f.binds(p, v) {
			for _, use := range p.uses {
				if use.root == v {
					return s, false
				}
			}
		}
		// A zero-value declaration has no Def bit on its implicit store.
		as, _ := f.stmt[p].(*ir.AssignStmt)
		switch {
		case as != nil && as.X == b.owner && sliceMoveCall(as) != nil:
			s = state{dynamic: true}
		case f.binds(p, b.owner) || as != nil && as.X == b.owner && as.Y == nil:
			s = state{dynamic: startsDynamic}
		case a.transfers[f.stmt[p]] == b.owner || a.free(f.stmt[p], b.owner):
			s.live, s.released = false, true
		case s.released && (f.binds(p, v) || f.binds(p, b.first)):
			return s, false
		case p.grow == b.owner:
			s.dynamic = true
			s.grew = save.Slot != nil
			s.live = s.live && s.stable
		case f.binds(p, b.first):
			s.grew = false
			retained := save.Owner == b.owner && save.Record != nil && save.Record == a.storage[b.owner]
			s.stable, s.live = !s.dynamic || retained, v == b.first
		case s.grew && p.def != nil && a.saves[p.def].Slot == save.Slot:
			// Another binding can replace this slot after growth. A
			// previous reader (including a derived view) must be dead.
			// Without growth both headers still share the same array.
			s.live = false
		case f.binds(p, v):
			s.live = true
		}
		return s, true
	})
}
