// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// SourcePragmas removes a noinline barrier introduced by the ownership
// pass. It prevents inlining of this body, but says nothing about the
// ordinary program's stack buffer. Importers need the same distinction.
// The checked function has no exported inline body in either case.
func SourcePragmas(fn *ir.Func) ir.PragmaFlag {
	if explicit, local := typecheck.Target.OwnershipSourceNoInline[fn]; local && !explicit {
		return fn.Pragma &^ ir.Noinline
	}
	return fn.Pragma
}

// A local header may be assigned from different owners on different
// paths. Keep all the sources, including assignments on loop backedges.
// This proof concerns observable capacity, independently of which loans
// the lifetime analysis can establish.
type capacityFlow struct {
	pending   []*ir.SliceExpr
	lengths   lengthWindows
	private   []*ir.Name
	results   map[*ir.CallExpr][]*ir.Name
	calls     []capacityCall
	borrowers []capacityCall
	sources   map[*ir.Name][]*ir.Name
	uses      map[*ir.Name]capacityUse
	work      []*ir.Name
}

// Record the original operands before lowering replaces declarations
// and inserts capacity reads for cleanup. Local view summaries become
// available only after bounds checking.
type capacityCall struct {
	call   *ir.CallExpr
	target *ir.Func
	index  int
	source *ir.Name
}

func (f *capacityFlow) resolve() {
	for _, v := range f.pending {
		if !f.lengths.withinLength(v) {
			f.mark(capacitySource(v.X), capacityUse{observed: true})
		}
	}
	if len(f.borrowers) != 0 {
		// A scalar borrower can itself consume returned views. Revisit
		// unresolved direct calls once their transitive effects are known.
		checked := f.lengths.capacityProofs()
		for _, edge := range f.borrowers {
			if directTarget(edge.call) != edge.target || edge.index >= len(edge.call.Args) || capacitySource(edge.call.Args[edge.index]) != edge.source || !checked.elementsOnly(edge.target, edge.index) {
				f.mark(edge.source, capacityUse{observed: true})
			}
		}
	}
	for _, edge := range f.calls {
		fact := typecheck.Target.OwnershipSummaries[edge.target]
		dst := f.results[edge.call]
		if len(dst) == 0 || !fact.ViewWithinLen || !fact.View.Dynamic || directTarget(edge.call) != edge.target ||
			edge.index == fact.View.Source && viewSource(edge.call) != edge.source {
			f.mark(edge.source, capacityUse{observed: true})
			continue
		}
		if edge.index == fact.View.Source {
			for _, x := range dst {
				f.link(x, edge.source)
			}
		}
	}
	f.propagate()
	for _, p := range f.private {
		if f.uses[p].observed {
			reject(p, "cannot observe a capacity affected by slice lowering")
		}
	}
}

type capacityUse struct {
	observed bool
	borrower ir.Node // a call or closure that may affect stack placement
}

// capacitySource follows operations that preserve a dependency on the
// original capacity. A full slice capped at len breaks the dependency.
func capacitySource(n ir.Node) *ir.Name {
	for {
		switch v := n.(type) {
		case *ir.Name:
			return v
		case *ir.SliceExpr:
			if cappedAtLength(v) {
				return nil
			}
			n = v.X
		case *ir.ConvExpr:
			if v.Op() != ir.OCONVNOP || !v.X.Type().IsSlice() {
				return nil
			}
			n = v.X
		case *ir.CallExpr:
			return viewSource(v)
		default:
			return nil
		}
	}
}

func (f *capacityFlow) assign(dst, src ir.Node) {
	x, ok := dst.(*ir.Name)
	if !ok || ir.IsBlank(x) || x.Type() == nil || !x.Type().IsSlice() {
		return
	}
	if call, ok := src.(*ir.CallExpr); ok && call.Op() == ir.OCALLFUNC {
		if f.results == nil {
			f.results = make(map[*ir.CallExpr][]*ir.Name)
		}
		f.results[call] = append(f.results[call], x)
	}
	f.link(x, capacitySource(src))
}

func (f *capacityFlow) link(x, y *ir.Name) {
	if y != nil && y != x {
		if f.sources == nil {
			f.sources = make(map[*ir.Name][]*ir.Name)
		}
		f.sources[x] = append(f.sources[x], y)
	}
}

// Each name can gain two facts. Propagate them separately since an
// inlinable borrower and a capacity read can occur on different paths.
func (f *capacityFlow) mark(x *ir.Name, use capacityUse) {
	if x == nil {
		return
	}
	old := f.uses[x]
	use.observed = use.observed || old.observed
	if old.borrower != nil {
		use.borrower = old.borrower
	}
	if use != old {
		if f.uses == nil {
			f.uses = make(map[*ir.Name]capacityUse)
		}
		f.uses[x] = use
		f.work = append(f.work, x)
	}
}

func (f *capacityFlow) propagate() {
	for len(f.work) != 0 {
		x := f.work[len(f.work)-1]
		f.work = f.work[:len(f.work)-1]
		for _, y := range f.sources[x] {
			f.mark(y, f.uses[x])
		}
	}
}

// Ordinary append can use its full small buffer once per stack frame.
// Inlining an owner into a loop shares that one use between iterations.
// A checked call keeps its own frame, so its cap can agree on the first
// invocation and differ on the next one. Inlining a borrower can also
// change which growth strategy the ordinary slice optimizer selects.
func (lengths lengthWindows) checkAppendCapacity(fn *ir.Func, privateCap map[*ir.Name]bool, converted ir.NameSet) *capacityFlow {
	checked := lengths.capacityProofs()
	stableFrame := SourcePragmas(fn)&ir.Noinline != 0 || entryFrame(fn)
	var candidates []*ir.CallExpr
	var saved map[*ir.AssignStmt]bool
	prefix := make(map[*ir.SliceExpr]bool)
	shortens := make(map[*ir.Name]bool)
	flow := capacityFlow{lengths: lengths}
	var reads map[ir.Node]*flowPoint
	windows := make(map[*ir.Name]*capacityWindows)
	// Even without cap, a write after append can reveal whether
	// the old and new headers still refer to the same array.
	for arg, b := range typecheck.Target.OwnershipSliceSaves[fn] {
		if !arg.AutoTemp() {
			flow.mark(b.Owner, capacityUse{observed: true})
		}
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch x := n.(type) {
		case *ir.AssignListStmt:
			if x.Op() == ir.OAS2 && len(x.Lhs) == len(x.Rhs) {
				for i, dst := range x.Lhs {
					flow.assign(dst, x.Rhs[i])
				}
			} else if x.Op() == ir.OAS2FUNC && len(x.Rhs) == 1 {
				for _, dst := range x.Lhs {
					flow.assign(dst, x.Rhs[0])
				}
			}
		case *ir.AssignStmt:
			flow.assign(x.X, x.Y)
			if record, _, src := bufferBinding(x); src != nil {
				flow.link(record, src)
			}
			// A proved self-truncation observes length alone. It may
			// leave even a previously nonempty slice empty on reentry.
			if p := prefixTarget(x); p != nil && !x.Def {
				// The early append-writer pass runs before bounds
				// inference. A reset to s[:0] is valid even for nil.
				v := x.Y.(*ir.SliceExpr)
				if saved == nil && privateCap != nil && savedLength(fn, x) != nil {
					saved = savedPrefixes(fn)
				}
				if v.Op() == ir.OSLICE && (lengths.withinLength(v) || resetBase(v) == p || saved[x]) {
					prefix[v] = true
					shortens[p] = true
				} else if privateCap[p] && selfPrefix(x, p) {
					// Local extent proofs become available during statement
					// checking. Require a length proof, not just a capacity
					// bounds check, before accepting the shortened header.
					prefix[v] = true
					shortens[p] = true
					flow.pending = append(flow.pending, v)
				}
			}
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				if v.Type().IsSlice() {
					flow.mark(v.Outer, capacityUse{observed: true, borrower: x})
				}
			}
		case *ir.UnaryExpr:
			if x.Op() == ir.OCAP && x.X.Type().IsSlice() && typecheck.Target.OwnershipStorageCaps[x] != x.X {
				if p, ok := x.X.(*ir.Name); ok && privateCap[p] && !converted.Has(p) && (initialMake(p, fn) != nil || zeroSliceLocal(p) && p.Curfn == fn) {
					if reads == nil {
						reads = make(map[ir.Node]*flowPoint)
					}
					reads[x] = nil
				} else {
					flow.mark(capacitySource(x.X), capacityUse{observed: true})
				}
			}
		case *ir.SliceExpr:
			// A view within len(s) cannot read spare capacity. Any later
			// operation that observes the capacity of that view follows
			// the projection back to its owner through capacitySource.
			if prefix[x] || lengths.withinLength(x) || cappedAtLength(x) {
				return
			}
			if p, ok := x.X.(*ir.Name); ok && privateCap[p] && x.Op() == ir.OSLICE {
				if windows[p] == nil {
					windows[p] = new(capacityWindows)
				}
				if windows[p].record(x) {
					return
				}
			}
			// A copy may depend on a private allocation even when it
			// has no allocation record itself. Wait for the proof at
			// the actual header, then propagate any observation back
			// through every assignment to its possible origins.
			if privateCap != nil && sliceProjection(x) != nil {
				flow.pending = append(flow.pending, x)
				return
			}
			flow.mark(capacitySource(x.X), capacityUse{observed: true})
		case *ir.CallExpr:
			if x.Op() == ir.OCALLFUNC && x.Fun.Op() == ir.ONAME && ir.IsOwnershipSliceMutator(x.Fun.Sym()) {
				return
			}
			if x.Op() == ir.OCALLFUNC {
				var call ir.Node
				callee := ir.StaticCalleeName(ir.StaticValue(x.Fun))
				if callee == nil || callee.Func == nil || SourcePragmas(callee.Func)&ir.Noinline == 0 {
					call = x
				}
				target := staticTarget(x)
				clone := cloneCallee(x)
				projects := !clone && !ownedSliceCall(x) && target != nil && (viewOutput(target) != nil || errorViewType(target.Type(), false) != nil)
				for i, arg := range x.Args {
					if !arg.Type().IsSlice() {
						if p, ok := arg.(*ir.Name); ok && bufferRecord(p.Type()) {
							flow.mark(p, capacityUse{observed: !checked.elementsOnly(target, i), borrower: call})
						}
						continue
					}
					src := capacitySource(arg)
					if src == nil {
						continue
					}
					// Even a length-only borrower can change stack
					// placement if another use observes capacity.
					use := capacityUse{borrower: call}
					if projects {
						flow.calls = append(flow.calls, capacityCall{x, target, i, src})
					} else if !clone && !checked.elementsOnly(target, i) {
						if privateCap != nil && target != nil && len(target.Body) != 0 && scalarResults(target.Type()) && directTarget(x) == target {
							flow.borrowers = append(flow.borrowers, capacityCall{x, target, i, src})
						} else {
							use.observed = true
						}
					}
					flow.mark(src, use)
				}
			} else if x.Op() == ir.OAPPEND && !x.IsDDD && typecheck.Target.OwnershipAppends[x] != nil {
				candidates = append(candidates, x)
			}
		}
	})
	flow.checkInitialCaps(fn, reads)
	flow.checkWindows(fn, windows)
	// Keep the original declarations even if lowering will remove
	// them from fn.Dcl. Delay checks that need a view summary or local length proof.
	if privateCap != nil {
		for _, p := range fn.Dcl {
			if privateCap[p] {
				flow.private = append(flow.private, p)
			}
		}
		if len(flow.calls) != 0 || len(flow.pending) != 0 || len(flow.borrowers) != 0 {
			return &flow
		}
	}
	flow.resolve()
	if privateCap != nil {
		return nil
	}
	for _, a := range candidates {
		p := a.Args[0].(*ir.Name)
		if !flow.uses[p].observed || typecheck.Target.OwnershipHeapGrowth[a] || !canUseAppendBuffer(a, shortens[p]) {
			continue
		}
		if call := flow.uses[p].borrower; call != nil {
			base.ErrorfAt(call.Pos(), 0, "ownership: slice capacity depends on inlining this borrow (use -l or a //go:noinline borrower)")
		} else if !stableFrame {
			base.ErrorfAt(a.Pos(), 0, "ownership: slice capacity may change if %v is inlined into a loop (use -l or //go:noinline)", fn.Sym())
		}
		delete(flow.uses, p)
	}
	return nil
}

// The full-buffer path requires an empty slice, an insufficient old cap,
// and a requested length no larger than the full buffer.
func canUseAppendBuffer(a *ir.CallExpr, shortens bool) bool {
	p := a.Args[0].(*ir.Name)
	width := p.Type().Elem().Size()
	count := int64(len(a.Args) - 1)
	if width == 0 || count*width > int64(base.Debug.VariableMakeThreshold) {
		return false
	}
	if as, ok := p.Defn.(*ir.AssignStmt); ok {
		if call, ok := as.Y.(*ir.CallExpr); ok {
			if size, large := largeSlice(typecheck.Target.OwnershipSliceMakes[call]); large && size.capacity >= count {
				// Even an initially empty slice has room for this many
				// elements. No growth here can fit in the small buffer.
				return false
			}
			if _, fixed := fixedCallee(call); fixed {
				// A certified owner always starts with non-zero capacity.
				return false
			}
		}
		if lit, ok := as.Y.(*ir.CompLitExpr); ok && lit.Op() == ir.OSLICELIT && (!shortens && lit.Len != 0 || lit.Len >= count) {
			return false
		}
		if m, ok := as.Y.(*ir.MakeExpr); ok && m.Op() == ir.OMAKESLICE {
			if !shortens && ir.Int64Val(m.Len) != 0 || bound(m.Cap, ir.Int64Val(m.Len)) >= count {
				return false
			}
		}
	}
	return true
}

// Go may also inline main into an explicit caller. Only the program entry
// itself is guaranteed a fresh frame without a noinline directive.
func entryFrame(fn *ir.Func) bool {
	if fn.Sym().Name != "main" || fn.Sym().Pkg.Name != "main" {
		return false
	}
	for _, caller := range typecheck.Target.Funcs {
		for _, stmt := range caller.Body {
			if ir.Any(stmt, func(n ir.Node) bool { return n == fn.Nname }) {
				return false
			}
		}
	}
	return true
}

// One bit covers every slice argument. An unverified argument leaves
// the whole call conservative. Scalar and checked error results cannot
// transmit a header. Their access mode is independent of capacity.
func validElementsSignature(fn *ir.Func, fact ir.OwnershipSummary) bool {
	sig := fn.Type()
	scalarCall := fact.Result == 0 && scalarResults(sig)
	stringCall := fact.Result == freshResult && (freshStringType(sig) || tupleText(sig, fact.ErrorResult, true) != nil || fact.ErrorResult && tupleText(sig, true, false) != nil)
	sliceCall := fact.Result == ownedSliceResult && (validOwnedSliceSignature(fn, fact, true) || validOwnedSliceSignature(fn, fact, false))
	errorCall := fact.ErrorResult && fact.Result == 0 && (errorSignature(sig) || checkedErrorSignature(sig))
	if !scalarCall && !stringCall && !sliceCall && !errorCall || requiresContract(fact) || fact.Unwinds || fact.Frozen || fact.AppendWriter ||
		sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() {
		return false
	}
	found := false
	for i, f := range sig.Params() {
		if copyResult(f.Type) {
			continue
		}
		if !view(f.Type) && !stringList(f.Type) || !borrowFormal(f) || !scalarCall && !errorCall && !readsParam(fact.ReadOnly, i) {
			return false
		}
		found = true
	}
	return found
}

// A slice receiver may read or modify elements without observing
// capacity. Keep this fact separate from read-only access. Restrict the
// method to a single header so the proof applies only to argument zero.
func sliceReceiverOnly(fn *ir.Func) bool {
	sig := fn.Type()
	recv := sig.Recv()
	if recv == nil || !view(recv.Type) || !scalarResults(sig) {
		return false
	}
	for _, p := range sig.Params() {
		if !scalar(p.Type) {
			return false
		}
	}
	return true
}

// An error-returning method with one slice parameter can certify
// that its behavior depends only on the visible elements. In particular,
// a writer may change those bytes while respecting this contract.
// Do not export the bit when it could refer to two slice headers.
func errorBufferMethod(sig *types.Type) bool {
	return sig.Recv() != nil && !sig.Recv().Type.IsSlice() && sig.NumParams() == 1 && view(sig.Param(0).Type) &&
		(errorSignature(sig) || checkedErrorSignature(sig))
}

type capacityProofs struct {
	memo    map[*ir.Name]bool
	trial   map[*ir.Name]bool
	lengths lengthWindows
}

func (windows lengthWindows) capacityProofs() capacityProofs {
	return capacityProofs{memo: make(map[*ir.Name]bool), lengths: windows}
}

// elementsOnly proves a borrower cannot distinguish two slices with
// identical elements, length and nilness but different capacities.
// A direct call may forward the header only if its callee does too.
func (checked capacityProofs) elementsOnly(fn *ir.Func, i int) bool {
	if fn == nil || i >= len(fn.Type().RecvParams()) {
		return false
	}
	// A generic instantiation can have a local body and a symbol
	// from another package. Use the proof on the body whenever it
	// is available. Only declarations need the exported contract.
	if fact := typecheck.Target.OwnershipSummaries[fn]; fact.WordOrder != 0 && i == fn.Type().NumRecvs() && validPrefix(fn, fact) {
		// A certified endian decoder reads exactly the specified bytes.
		return true
	}
	if len(fn.Body) == 0 || descriptorOperation(fn) {
		fact := typecheck.Target.OwnershipSummaries[fn]
		if i == 0 && fn.Type().Recv() != nil && bufferRecord(fn.Type().Recv().Type) {
			return fact.ReceiverElementsOnly
		}
		return fact.ElementsOnly && fn.Type().RecvParams()[i].Type.IsSlice()
	}
	p, ok := fn.Type().RecvParams()[i].Nname.(*ir.Name)
	if !ok || p == nil || p.Curfn != fn || p.Addrtaken() || !view(p.Type()) && !stringList(p.Type()) && !bufferRecord(p.Type()) {
		return false
	}
	if yes, seen := checked.memo[p]; seen {
		return yes
	}
	if checked.trial != nil {
		return checked.tryElements(p)
	}

	// A cycle of calls forwarding headers cannot reveal capacity
	// on its own. Start with every reached parameter provisionally
	// safe. If an observation disproves one, recheck the successes
	// that may have relied on it before publishing any of them.
	// Each retry permanently rules out at least one parameter.
	checked.trial = make(map[*ir.Name]bool)
	for {
		before := len(checked.memo)
		if !checked.tryElements(p) {
			return false
		}
		if len(checked.memo) == before {
			for x := range checked.trial {
				checked.memo[x] = true
			}
			return true
		}
		clear(checked.trial)
	}
}

func (checked capacityProofs) tryElements(p *ir.Name) bool {
	if checked.trial[p] {
		return true
	}
	checked.trial[p] = true
	var ok bool
	if bufferRecord(p.Type()) {
		ok = checked.bufferElements(p.Curfn, p)
	} else {
		ok = checked.sliceElements(p.Curfn, p, nil)
	}
	if !ok {
		checked.memo[p] = false
	}
	return ok
}

// The header is either a parameter or the unique projection of a
// borrowed record. Check this header in isolation so an unrelated
// argument can still observe its own capacity.
func (checked capacityProofs) sliceElements(fn *ir.Func, p *ir.Name, projection *ir.AssignStmt) bool {
	// A projection copies the capacity dependency to a new header.
	// Follow each copy independently, including its calls and guards.
	work := []*ir.Name{p}
	origins := map[*ir.Name]*ir.AssignStmt{p: projection}
	for len(work) != 0 {
		x := work[len(work)-1]
		work = work[:len(work)-1]
		var windows capacityWindows
		if !windows.checkUses(checked, fn, x, origins[x]) {
			// With no slice result, a proof for all slice operations
			// in the body also covers aliases with multiple origins.
			return scalarResults(fn.Type()) && checked.lengths.visibleOnly(fn, checked, typecheck.Target)
		}
		for y, as := range windows.copies {
			if _, seen := origins[y]; seen {
				return false
			}
			origins[y] = as
			work = append(work, y)
		}
	}
	return true
}

func (windows *capacityWindows) checkUses(checked capacityProofs, fn *ir.Func, p *ir.Name, projection *ir.AssignStmt) bool {
	var observes func(ir.Node, ir.Node) bool
	observes = func(n, parent ir.Node) bool {
		if n.Op() == ir.OCLOSURE {
			return true
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
			if child != p {
				return observes(child, n)
			}
			switch n := n.(type) {
			case *ir.Decl:
				return projection == nil || n.X != p
			case *ir.AssignStmt:
				if n == projection {
					return false
				}
				if n.Y == p && n.X != p {
					return !windows.copyHeader(p, n)
				}
				_, ok := cursorUpdate(n, p)
				return !ok
			case *ir.SliceExpr:
				return n.X != p || !windows.borrow(checked, p, n, parent)
			case *ir.CallExpr:
				return !checked.forwards(n, p)
			case *ir.ConvExpr:
				return !readsBytes(n, p)
			case *ir.BinaryExpr:
				// copy uses the two lengths and the elements. Neither
				// operand exposes capacity, even for overlapping slices.
				if n.Op() == ir.OCOPY && (n.X == p || n.Y == p) {
					return false
				}
				return n.Op() != ir.OEQ && n.Op() != ir.ONE || !(n.X == p && ir.IsNil(n.Y) || n.Y == p && ir.IsNil(n.X))
			case *ir.IndexExpr:
				return n.X != p
			case *ir.RangeStmt:
				return n.X != p
			case *ir.UnaryExpr:
				return n.Op() != ir.OLEN && n.Op() != ir.OCLEAR
			}
			return true
		})
	}
	for _, stmt := range fn.Body {
		if observes(stmt, nil) {
			return false
		}
	}
	if len(windows.reads) == 0 {
		return true
	}
	g, entry := joinedGraph(fn, nil, nil)
	return g.valid && windows.prove(g.forward, entry, p, projection)
}

// The receiver and an explicit slice argument are separate loans.
// Follow forwarding calls until a method projects the buffer. At
// that point its local copies must only access visible elements and
// no slice header may leave the method.
func (checked capacityProofs) bufferElements(fn *ir.Func, p *ir.Name) bool {
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		if n != p {
			return n.Op() == ir.OCLOSURE || w.children(n)
		}
		switch parent := w.parent.(type) {
		case *ir.SelectorExpr:
			if bufferProjection(parent) != p {
				return parent.Op() != ir.ODOTPTR || !scalar(parent.Type()) && textProjection(parent) != p
			}
			as, ok := w.grand.(*ir.AssignStmt)
			if !ok || !as.Def || as.Y != parent {
				return true
			}
			x, ok := as.X.(*ir.Name)
			return !ok || x.Defn != as || x.Class != ir.PAUTO || x.Curfn != fn || x.Addrtaken() ||
				x.IsClosureVar() || ir.Reassigned(x) || !checked.sliceElements(fn, x, as)
		case *ir.CallExpr:
			return !checked.forwards(parent, p)
		}
		return true
	}
	return !w.visit(fn)
}

// A capacity read that still sees a source make or nil cannot observe
// the storage policy of later growth. Follow every incoming path back
// to the declaration, including loop backedges and branch joins.
func initialMake(p *ir.Name, fn *ir.Func) *ir.AssignStmt {
	if p.Class != ir.PAUTO || p.Curfn != fn || p.Addrtaken() || p.IsClosureVar() {
		return nil
	}
	as, ok := p.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != p || as.Y == nil || as.Y.Op() != ir.OMAKESLICE {
		return nil
	}
	return as
}

func (f *capacityFlow) checkInitialCaps(fn *ir.Func, reads map[ir.Node]*flowPoint) {
	if len(reads) == 0 {
		return
	}
	r := new(valueFlow).graph(fn, reads)
	for n, at := range reads {
		x := n.(*ir.UnaryExpr).X.(*ir.Name)
		if r == nil || at == nil || r.blocked[x] || !r.initialHeader(at, x, initialMake(x, fn)) {
			f.mark(x, capacityUse{observed: true})
		}
	}
}

func (r *reachingValues) initialHeader(at *flowPoint, x *ir.Name, decl *ir.AssignStmt) bool {
	seen := make(map[*flowPoint]bool)
	work := []*flowPoint{at}
	found := false
	for len(work) > 0 {
		i := len(work) - 1
		p := work[i]
		work = work[:i]
		if seen[p] {
			continue
		}
		seen[p] = true
		if p == r.entry || len(p.pred) == 0 {
			return false
		}
		for _, prev := range p.pred {
			stmt := r.flow.stmt[prev]
			if decl != nil && stmt == decl {
				found = true
				continue
			}
			if as, ok := stmt.(*ir.AssignStmt); ok && decl == nil && as.X == x && as.Y == nil && recordDecl(as, x) {
				found = true
				continue
			}
			if writesIndex(stmt, x, nil) {
				return false
			}
			work = append(work, prev)
		}
	}
	return found
}
