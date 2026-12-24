// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Reconstruct ownership from the lowered declarations and certified callees.
// Each binding has a single definition in its block. A loop reuses a slot
// only after the previous iteration has discharged all its local owners.
type frameOwner struct {
	fallible  bool
	sizeGuard *ir.IfStmt
	def       ir.Node
	bytes     int64
	length    int64 // confirmed initial slice length, zero if unavailable
}

type fixedAudit struct {
	rotations    map[*ir.AssignListStmt]bool // true after lexical verification, removed by flow
	rotated      ir.NameSet                  // fresh pointer slots requiring a permutation proof
	oracle       *ir.ReassignOracle
	useWalk      nodeWalk
	early        map[ir.Node]*ir.Name // candidate releases before the end of the block
	viewCaller   *ir.Func
	tuple        *ir.AssignListStmt
	exchange     *ir.AssignListStmt // word exchange immediately followed by a cancellation exit
	returning    *ir.ReturnStmt
	returns      []ir.OwnershipEpilogue
	owners       map[*ir.Name]frameOwner
	textTuples   map[ir.Node][]*ir.Name             // independent snapshots in result order
	containers   map[ir.Node]*ir.Name               // map, string or growing slice declaration
	storage      map[*ir.Name]*ir.Name              // growing slice to allocation record
	saves        map[*ir.Name]ir.OwnershipSliceSave // saved argument to verified allocation
	savedSlots   map[*ir.Name]*ir.Name              // slot to original backing record
	records      map[*ir.Name]*ir.AssignStmt        // allocation record to initializer
	statements   map[ir.Node]ir.Node
	acquisitions map[ir.Node]*ir.AssignStmt // checked failure block to successful binding
	views        map[*ir.Name]viewBinding
	selections   map[*ir.Name]*joinedLoan // rebinding among stable frame allocations
	bufferFields map[*ir.StructKeyExpr]*ir.Name
	localSlices  map[*ir.Name]*ir.AssignStmt // local sources for returned or projected views
	moves        map[*ir.Name]*ir.Name       // destination to previous binding
	slots        map[*ir.Name]int            // cleanup position of a moved allocation
	transfers    map[ir.Node]*ir.Name        // conditional moves of a recorded allocation
	stackGrowth  ir.NameSet                  // append sites eligible for a stack buffer
	defined      map[*ir.Name]bool
	exits        int
	targets      []frameTarget
	problem      string
	at           ir.Node
}

func checkFixedConsumers(pkg *ir.Package, optimize bool, report func(ir.Node, string)) {
	for _, fn := range pkg.Funcs {
		fact := pkg.OwnershipSummaries[fn]
		if len(fact.SliceResults) != 0 && !verifySliceResults(pkg, fn, fact) {
			report(fn, "frame audit: invalid slice result contract")
			continue
		}
		if fact.Result == stringViewResult && (!validStringView(fn, fact) || !explicitHeaderResults(fn, stringViewFields(fn), (*types.Type).IsString) || !validViewReturns(fn, fact.View)) {
			report(fn, "frame audit: invalid returned string projection")
			continue
		}
		if fact.View.Dynamic && !validDynamicView(fn, fact.View) {
			report(fn, "frame audit: invalid returned slice projection")
			continue
		}
		if defs := pkg.OwnershipLists[fn]; len(defs) != 0 || returnsList(fn) {
			if reason := verifyListResults(fn, defs, pkg.OwnershipEarlyDrops[fn]); reason != "" {
				report(fn, "list audit: "+reason)
				continue
			}
			if pkg.OwnershipFrameCalls[fn] == nil {
				delete(pkg.OwnershipEarlyDrops, fn)
			}
		}
		if len(pkg.OwnershipSliceSaves[fn]) > 0 && !verifySliceSaves(pkg, fn) {
			report(fn, "frame audit: invalid retained slice storage")
			continue
		}
		calls := pkg.OwnershipFrameCalls[fn]
		if call := instanceWrapper(fn); call != nil && call.NoInline && calls == nil && fn.Type().NumResults() > 0 {
			continue
		}
		if cloneResult(fn) {
			var valid bool
			ir.WithFunc(fn, func() { valid = lowerClone(fn) })
			if !valid {
				report(fn, "unverified slice clone body")
			}
			continue
		}
		if returnsOwnedSlice(fn) && !ownedSliceSignature(fn) {
			report(fn, "frame audit: invalid fresh slice signature")
			continue
		}
		if calls == nil && !returnsOwnedSlice(fn) {
			for v, b := range pkg.OwnershipLocalBorrows[fn] {
				if v.Type().IsSlice() && b.View == nil {
					report(v, "frame audit: missing consumer for local slice view")
				}
			}
			// Inlining and other rewrites can introduce a call in a function
			// the source checker never recorded. Check those bodies as well.
			a := fixedAudit{viewCaller: fn}
			if !a.uses(fn, nil) {
				report(a.at, "frame audit: "+a.problem)
			}
			continue
		}
		delete(pkg.OwnershipFrameCalls, fn)
		if !fixedHost(fn) {
			report(fn, "frame audit: invalid allocation consumer")
			continue
		}
		a := fixedAudit{
			viewCaller: fn,
			owners:     make(map[*ir.Name]frameOwner),
			defined:    make(map[*ir.Name]bool),
			early:      pkg.OwnershipEarlyDrops[fn],
		}
		delete(pkg.OwnershipEarlyDrops, fn)
		var transferred ir.NameSet
		ir.VisitList(fn.Body, func(as ir.Node) {
			if store, ok := as.(*ir.AssignStmt); ok && sliceMoveCall(store) != nil {
				if p, ok := store.X.(*ir.Name); ok {
					transferred.Add(p)
				}
				if call := sliceMoveCall(store); len(call.Args) == 4 {
					if src := sliceTransferOwner(call.Args[0]); src != nil {
						transferred.Add(src)
					}
				}
			}
			if borrowRuntimeCall(as) == "ownershipSendSlice" {
				call := as.(*ir.CallExpr)
				if len(call.Args) == 4 {
					if p := sliceTransferOwner(call.Args[1]); p != nil {
						transferred.Add(p)
					}
				}
			}
			// Recover which zero declarations can become results.
			// Other nil slices can still grow into local scratch buffers.
			if ret, ok := as.(*ir.ReturnStmt); ok && returnsOwnedSlice(fn) {
				for _, v := range ret.Results {
					if p, _ := sliceTransfer(v); p != nil {
						transferred.Add(p)
					}
				}
				return
			}
			for i, src := range frameSources(as) {
				p, rhs := src.owner, src.value
				call, ok := rhs.(*ir.CallExpr)
				if !ok {
					continue
				}
				fact, exists := calls[ir.OwnershipResult{Call: call, Index: i}]
				if !exists {
					continue
				}
				record := pkg.OwnershipAppends[call]
				if _, tuple := as.(*ir.AssignListStmt); tuple {
					record = fact.Storage
					fact.Storage = nil
				}
				guard := fact.SizeGuard
				if guard != nil {
					if !verifiedSizeGuard(guard, pkg.OwnershipSliceMakes[call]) {
						report(as, "frame audit: invalid slice size guard")
						return
					}
					fact.SizeGuard = nil
				}
				if drop := fact.EarlyDrop; drop != nil {
					if a.early[drop] != nil {
						report(as, "frame audit: shared early release")
						return
					}
					if a.early == nil {
						a.early = make(map[ir.Node]*ir.Name)
					}
					a.early[drop] = p
					fact.EarlyDrop = nil
				}
				if !fixedAcquisition(fn, as, p, call) || fact != frameCall(pkg, p, call, i) || a.owners[p].def != nil {
					report(as, "frame audit: invalid allocation binding")
					return
				}
				var bytes, length int64
				switch {
				case p.Type().IsSlice() && (cloneCallee(call) || ownedSliceCall(call) || borrowRuntimeCall(call) == "ownershipReceiveSlice" || pkg.OwnershipSliceMakes[call] != nil):
					if m := pkg.OwnershipSliceMakes[call]; m != nil && !verifiedSizedSlice(call, m) {
						report(as, "frame audit: invalid slice allocation size")
						return
					}
					if record == nil {
						report(as, "frame audit: missing slice allocation record")
						return
					}
				case p.Type().IsSlice():
					fact, ok := fixedCallee(call)
					if !ok {
						report(as, "frame audit: missing fixed slice certificate")
						return
					}
					bytes = int64(fact.SliceCap * fact.ElemBytes)
					// A local factory has already passed checkFixedFactories.
					// Imports carry the same verified length in their summary.
					length = int64(fact.SliceLen)
				case p.Type().IsPtr():
					if a.reassigned(p) {
						a.rotated.Add(p)
					}
					if !framePointer(call, false) {
						report(as, "frame audit: invalid fresh pointer acquisition")
						return
					}
					bytes = p.Type().Elem().Size()
				default:
					report(as, "frame audit: unsupported allocation kind")
					return
				}
				fallible := p.Type().IsPtr() && pkg.OwnershipSummaries[directTarget(call)].Unwinds
				a.owners[p] = frameOwner{def: as, bytes: bytes, length: length, sizeGuard: guard, fallible: fallible}
				if base.Flag.LowerM > 1 && bytes != 0 {
					base.WarnfAt(as.Pos(), "ownership: verified allocation of %d bytes for %v", bytes, p)
				}
			}
		})
		if len(a.owners) != len(calls) {
			report(fn, "frame audit: acquisition was removed or moved")
			continue
		}
		if a.oracle != nil {
			a.findMoves(fn, a.oracle)
		}
		a.findSelections(fn, pkg.OwnershipSelections[fn])
		a.containersIn(pkg, fn, calls)
		for decl, p := range a.containers {
			as, ok := decl.(*ir.AssignStmt)
			if !ok {
				continue
			}
			if a.zeroSliceDecl(as, p) || rowSlice(p.Type()) && emptyPointerSlice(as, p) {
				if transferred.Has(p) {
					// The zero record is the complete acquisition. Only
					// checked appends can install a backing array.
					a.owners[p] = frameOwner{def: as}
					delete(a.containers, as)
					continue
				}
				if a.localSlices == nil {
					a.localSlices = make(map[*ir.Name]*ir.AssignStmt)
				}
				a.localSlices[p] = as
			}
		}
		if len(a.owners) == 0 {
			report(fn, "frame audit: missing fresh slice acquisition")
			continue
		}
		a.findViews(fn)
		for v, b := range pkg.OwnershipLocalBorrows[fn] {
			if v.Type().IsSlice() && b.View == nil && (a.views[v].owner != b.Root || a.localSlices[b.Root] == nil && !borrowedStorage(b.Root, true)) {
				report(v, "frame audit: missing local slice source")
			}
		}
		// Track the definition of every private array released before
		// frame cleanup, including those without any borrowed views.
		for _, p := range a.early {
			if def, ok := p.Defn.(*ir.AssignStmt); ok && a.containers[def] == p && privateSliceDecl(def, p) {
				if a.localSlices == nil {
					a.localSlices = make(map[*ir.Name]*ir.AssignStmt)
				}
				a.localSlices[p] = def
			}
		}
		if saves := pkg.OwnershipSliceSaves[fn]; len(saves) > 0 {
			a.saves = saves
			a.savedSlots = make(map[*ir.Name]*ir.Name)
			for arg, b := range saves {
				def, _ := b.Owner.Defn.(*ir.AssignStmt)
				if def == nil || a.owners[b.Owner].def != def && a.containers[def] != b.Owner ||
					a.storage[b.Owner] != b.Record || a.records[b.Record] == nil || a.records[b.Slot] != nil ||
					arg.Addrtaken() || !a.savedHeader(arg, b.Owner) {
					a.fail(arg, "invalid saved frame allocation")
					break
				}
				a.savedSlots[b.Slot] = b.Record
			}
		}
		a.verifyLifetimes(fn)
		if a.problem != "" {
			report(a.at, "frame audit: "+a.problem)
			continue
		}
		if base.Errors() != 0 {
			continue
		}
		if optimize && len(a.saves) == 0 {
			ir.WithFunc(fn, func() {
				a.scalarize(fn)
				a.shareReturns(fn)
			})
		}
		if base.Errors() == 0 && base.Flag.LowerM > 1 {
			base.WarnfAt(fn.Pos(), "ownership: verified %d fixed allocations in %v on %d exits", len(calls), fn, a.exits)
		}
	}
	for call := range pkg.OwnershipViews {
		report(call, "frame audit: returned slice view disappeared during compilation")
	}
	for fn := range pkg.OwnershipEarlyDrops {
		report(fn, "frame audit: missing early release consumer")
	}
	for fn := range pkg.OwnershipFrameCalls {
		report(fn, "frame audit: allocation consumer disappeared during compilation")
	}
}

// Reconstruct lexical availability separately from the list of
// outstanding allocations. Every recorded early release must be found
// in both traversals before views and optimizations can rely on it.
func (a *fixedAudit) verifyLifetimes(fn *ir.Func) {
	if len(a.rotated) != 0 && !a.rotationUses(fn) {
		a.fail(fn, "invalid fresh pointer acquisition: a reassigned frame owner requires a rotation without retained aliases")
		return
	}
	if !a.uses(fn, nil) {
		return
	}
	for as := range a.textTuples {
		if a.statements[as] == nil {
			a.fail(as, "missing string result declaration")
			return
		}
	}
	for as := range a.containers {
		if a.statements[as] == nil {
			a.fail(as, "missing container declaration")
			return
		}
	}
	a.flow(fn.Body, nil, true)
	if len(a.rotations) != 0 {
		a.fail(fn, "unverified frame rotation")
		return
	}
	if len(a.early) != 0 {
		a.fail(fn, "missing early release")
	}
	if a.problem == "" {
		a.verifyViews(fn)
	}
}

// findMoves follows defining assignments in lexical order. A move has
// no allocation of its own. Its destination inherits the source's exact
// storage type and position in the release order.
func (a *fixedAudit) findMoves(fn *ir.Func, oracle *ir.ReassignOracle) {
	ir.VisitList(fn.Body, func(n ir.Node) {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return
		}
		src := movedPointer(as)
		if src == nil || a.owners[src].def == nil {
			return
		}
		dst := as.X.(*ir.Name)
		if dst.Curfn != fn || dst.Class != ir.PAUTO || dst.Addrtaken() || dst.Esc() == ir.EscHeap ||
			a.owners[dst].def != nil || oracle.Reassigned(dst) {
			a.fail(as, "invalid pointer move")
			return
		}
		if a.moves == nil {
			a.moves = make(map[*ir.Name]*ir.Name)
			a.slots = make(map[*ir.Name]int)
		}
		a.moves[dst] = src
		a.owners[dst] = frameOwner{def: as, bytes: a.owners[src].bytes}
	})
}

func fixedAcquisition(fn *ir.Func, as ir.Node, p *ir.Name, call *ir.CallExpr) bool {
	t := call.Type()
	if tuple, ok := as.(*ir.AssignListStmt); ok {
		if ownedSliceTuple(tuple) != call || !verifiedAssignmentTemps(fn, call.Fun.Type(), sliceCallInit(tuple.Rhs[0]), tuple) ||
			typecheck.Target.OwnershipSummaries[directTarget(call)].Unwinds != (sliceGuardBlock(tuple) != nil) {
			return false
		}
		if sliceGuardBlock(tuple) != nil && !ir.IsBlank(tuple.Lhs[len(tuple.Lhs)-1]) {
			return false
		}
		i := slices.Index(tuple.Lhs, ir.Node(p))
		if i < 0 || !call.Fun.Type().Result(i).Type.IsSlice() {
			return false
		}
		t = call.Fun.Type().Result(i).Type
	}
	return call.NoInline && p.Curfn == fn && p.Class == ir.PAUTO && p.Defn == as &&
		!p.Addrtaken() && p.Esc() != ir.EscHeap && types.Identical(p.Type(), t)
}

func (a *fixedAudit) fail(n ir.Node, msg string) {
	if a.problem == "" {
		a.at = n
		a.problem = msg
	}
}

// A hidden result temporary may hold a slice only for the exact
// initializer of a checked view tuple. The call audit validates each
// temporary and its destination while visiting the initializer.
func (a *fixedAudit) frameInitializer(n, holder, parent ir.Node) bool {
	switch n.Op() {
	case ir.OBLOCK:
		return sliceGuardBlock(a.tuple) == n && checkedSliceSignal(n.(*ir.BlockStmt)) != nil
	case ir.ODCL, ir.OAS, ir.OAS2:
		return true
	case ir.OAS2MAPR, ir.OAS2FUNC:
		as := n.(*ir.AssignListStmt)
		if call := ownedSliceTuple(a.tuple); call != nil && resultCallInit(a.tuple.Rhs[0]) == as {
			for _, src := range frameSources(a.tuple) {
				if a.owners[src.owner].def != a.tuple {
					return false
				}
			}
			return verifiedAssignmentTemps(a.viewCaller, call.Fun.Type(), as, a.tuple)
		}
		if call := viewTuple(a.tuple); call != nil && resultCallInit(a.tuple.Rhs[0]) == as {
			return typecheck.Target.OwnershipViews[call].Tuple == a.tuple
		}
		if as.Op() == ir.OAS2FUNC && len(as.Rhs) == 1 {
			call, _ := as.Rhs[0].(*ir.CallExpr)
			if call != nil && a.textInitializer(call, as, holder, parent) {
				return true
			}
			if directErrorCall(call) && frameErrorResults(errorTarget(call)) {
				if resultCallInit(holder) == as && verifiedErrorTest(a.viewCaller, call, as, holder, parent) {
					return true
				}
				return verifiedAssignmentTemps(a.viewCaller, call.Fun.Type(), as, a.tuple)
			}
		}
		for _, dst := range as.Lhs {
			if !ir.IsBlank(dst) && !scalar(dst.Type()) {
				return false
			}
		}
		return true
	}
	return false
}

// Only the final message and identity may use the error certificate.
// A borrowed data field needs its own caller-storage proof.
func (a *fixedAudit) staticErrorPair(ret *ir.ReturnStmt) bool {
	fn := a.viewCaller
	if fn == nil || len(ret.Results) != fn.Type().NumResults() {
		return false
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	return frameErrorResults(fn) || fact.Result == stringViewResult && fact.ErrorResult
}

// A tuple can carry string headers through an allocation frame. Its
// snapshot audit already checked aliases and transfers. Reconstruct the
// exact result slots after escape analysis, including the static error
// pair, and match fresh acquisitions against the frame's cleanup list.
func (a *fixedAudit) textInitializer(call *ir.CallExpr, inner *ir.AssignListStmt, holder, parent ir.Node) bool {
	as := a.tuple
	if as == nil || parent != as || len(as.Rhs) == 0 || holder != as.Rhs[0] || resultCallInit(holder) != inner {
		return false
	}
	target := directTarget(call)
	if target == nil || call.Fun != target.Nname || len(call.Args) != target.Type().NumParams() || call.Type() != target.Type().ResultsTuple() ||
		call.GoDefer || call.IsDDD || call.DeferAt != nil || len(call.KeepAlive) != 0 {
		return false
	}
	if owners := a.textTuples[as]; len(owners) != 0 {
		if !slices.Equal(owners, tupleTextOwners(as)) {
			return false
		}
	} else if splitSource(as) != call && !literalTextTuple(target) {
		return false
	}
	return verifiedAssignmentTemps(a.viewCaller, target.Type(), inner, as)
}

// Visit each branch in its own lexical scope. Check non-body operands,
// including hidden operands, with only the incoming owners in scope.
func (a *fixedAudit) children(n ir.Node, lists ...ir.Nodes) bool {
	if !a.registerStatements(n, lists...) {
		return false
	}
	if ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
		return a.statements[child] != n && !a.uses(child, n)
	}) {
		return false
	}
	return a.statementUses(n, lists...)
}

func (a *fixedAudit) registerStatements(n ir.Node, lists ...ir.Nodes) bool {
	if a.statements == nil {
		a.statements = make(map[ir.Node]ir.Node)
	}
	for _, list := range lists {
		for _, stmt := range list {
			if a.statements[stmt] != nil {
				a.fail(stmt, "repeated statement in allocation frame")
				return false
			}
			a.statements[stmt] = n
		}
	}
	return true
}

// A guarded acquisition is a single declaration in its enclosing scope.
// Its nil edge can use only the preceding bindings. The declaration
// becomes visible to later statements on the success edge.
func (a *fixedAudit) acquisition(b *ir.BlockStmt, parent ir.Node) bool {
	if a.statements[b] != parent {
		a.fail(b, "invalid guarded pointer acquisition")
		return false
	}
	as := b.List[0].(*ir.AssignStmt)
	guard := b.List[1].(*ir.IfStmt)
	if !a.registerStatements(parent, b.List) || !a.registerStatements(guard, guard.Body) {
		return false
	}
	// checkedAcquisition has verified the whole test and excluded
	// references to the pending slot, including hidden operands.
	if !a.statementUses(guard, guard.Body) || !a.uses(as, parent) {
		return false
	}
	if a.acquisitions == nil {
		a.acquisitions = make(map[ir.Node]*ir.AssignStmt)
	}
	a.acquisitions[b] = as
	return true
}

func (a *fixedAudit) statementUses(n ir.Node, lists ...ir.Nodes) bool {
	for _, list := range lists {
		// A verified adoption consumes the statement after its binding.
		for i := 0; i < len(list); i++ {
			stmt := list[i]
			if branch, ok := stmt.(*ir.IfStmt); ok && len(branch.Body) != 0 && borrowRuntimeCall(branch.Body[0]) == "ownershipRegister" {
				wait := frameWait(a.viewCaller, branch, branch.Body)
				if wait == nil || !a.frameSelection(branch.Body[:len(branch.Body)-2], wait.Lhs[0], list[i+1:]) {
					a.fail(stmt, "invalid select registration or dispatch in allocation frame")
					return false
				}
				a.exchange = wait
			}
			if as, ok := stmt.(*ir.AssignListStmt); ok && i+1 < len(list) && frameExchange(a.viewCaller, as, list[i+1]) {
				a.exchange = as
			}
			if !a.uses(stmt, n) {
				return false
			}
			// Only a local declaration can end within this statement list.
			// The ordinary use checks now reject even hidden reads of
			// the old owner or views derived from it after this point.
			// The snapshot audit follows string headers and their aliases.
			if p := a.early[stmt]; p != nil && p.Type().IsMap() {
				def, _ := p.Defn.(*ir.AssignStmt)
				if a.containers[def] != p || a.statements[def] != n || !a.free(stmt, p) {
					a.fail(stmt, "invalid early map release")
					return false
				}
			} else if p != nil && rowSlice(p.Type()) {
				def := a.localSlices[p]
				if !a.defined[p] || def == nil || a.containers[def] != p || a.statements[def] != n || i+1 >= len(list) || !a.rowRelease(p, stmt, list[i+1]) {
					a.fail(stmt, "invalid early row release")
					return false
				}
				a.defined[p] = false
			} else if p != nil && !p.Type().IsString() {
				def := a.owners[p].def
				if def == nil {
					def = a.localSlices[p]
				}
				if !a.defined[p] || def == nil || a.statements[def] != n || !a.free(stmt, p) {
					a.fail(stmt, "invalid early release")
					return false
				}
				a.defined[p] = false
			}
			for _, src := range frameSources(stmt) {
				p, rhs := src.owner, src.value
				if a.owners[p].def != stmt || a.storage[p] == nil {
					continue
				}
				if borrowRuntimeCall(rhs) == "ownershipReceiveSlice" {
					if i+1 >= len(list) || !receivedSliceGuard(a.viewCaller, rhs, list[i+1]) {
						a.fail(stmt, "missing slice receive cancellation guard")
						return false
					}
					continue
				}
				if as, ok := stmt.(*ir.AssignStmt); ok && a.zeroSliceDecl(as, p) {
					continue
				}
				i++
				if i >= len(list) || !a.validAdoption(list[i], p) {
					a.fail(stmt, "missing or incorrect initial slice allocation record")
					return false
				}
			}
		}
		for _, stmt := range list {
			if as := a.acquisitions[stmt]; as != nil {
				stmt = as
			}
			if as, ok := stmt.(*ir.AssignListStmt); ok {
				for _, dst := range as.Lhs {
					if p, ok := dst.(*ir.Name); ok && p.Defn == as && (a.views[p].source != nil || a.owners[p].def == as) {
						a.defined[p] = false
					}
				}
			}
			if as, ok := stmt.(*ir.AssignStmt); ok {
				if p, ok := as.X.(*ir.Name); ok && (a.owners[p].def == as || a.localSlices[p] == as || a.views[p].source != nil && p.Defn == as) {
					a.defined[p] = false
				}
			}
		}
	}
	return true
}

func (a *fixedAudit) usesChildren(n ir.Node) bool {
	w := &a.useWalk
	if w.visit == nil {
		w.visit = func(child ir.Node) bool { return !a.uses(child, w.parent) }
	}
	return !w.children(n)
}

func (a *fixedAudit) uses(n, parent ir.Node) bool {
	if as, ok := n.(*ir.AssignListStmt); ok {
		if verified, rotation := a.rotations[as]; rotation {
			if verified || !a.rotation(as, parent) {
				a.fail(as, "invalid frame rotation")
				return false
			}
			a.rotations[as] = true
			return true
		}
	}
	if as, ok := n.(*ir.AssignStmt); ok {
		if call := sliceMoveCall(as); call != nil {
			if !a.moveSlice(as, parent, call) {
				a.fail(as, "invalid slice ownership replacement")
				return false
			}
			return true
		}
	}
	if ret, ok := n.(*ir.ReturnStmt); ok && returnsOwnedSlice(a.viewCaller) {
		moved, ok := a.returnedSlices(ret)
		for p := range moved {
			if !a.defined[p] {
				ok = false
			}
		}
		if !ok || a.statements[ret] != parent {
			a.fail(n, "unverified slice transfer")
			return false
		}
		return true
	}
	name := borrowRuntimeCall(n)
	if name == "ownershipSendSlice" || name == "ownershipReceiveSlice" || name == "ownershipOfferSlice" {
		if len(a.owners) == 0 || !a.sliceMessage(n.(*ir.CallExpr), parent, name == "ownershipSendSlice") {
			a.fail(n, "invalid channel transfer of slice storage")
			return false
		}
		return true
	}
	if len(a.owners) != 0 && name != "" && name != "ownershipFree" && name != "ownershipMakeSlice" {
		if name == "ownershipAlloc" {
			// Only the recorded initializer may create storage.
			// Matching the allocator and byte count alone would
			// also accept a second call without a release.
			if as, ok := parent.(*ir.AssignStmt); ok && as.Y == n {
				if p, ok := as.X.(*ir.Name); ok && a.owners[p].def == as && directAllocation(n.(*ir.CallExpr)) {
					return a.usesChildren(n)
				}
			}
		}
		if a.frameWordCall(n.(*ir.CallExpr), name, parent) {
			return a.usesChildren(n)
		}
		if name == "ownershipFatal" && (a.rangeDeferFailure(n, parent) || a.rangeFailure(n, parent)) {
			return true
		}
		if name == "ownershipDropRows" && a.statements[n] == parent {
			call := n.(*ir.CallExpr)
			if len(call.Args) == 2 {
				p, _ := call.Args[0].(*ir.Name)
				if p != nil && rowSlice(p.Type()) && a.storage[p] != nil && elementRelease(n, p) {
					return true
				}
			}
		}
		if name == "ownershipCloneSlice" {
			if app, ok := parent.(*ir.CallExpr); ok && verifiedRowAppend(app, typecheck.Target.OwnershipAppends[app]) && app.Args[1] == n {
				return a.usesChildren(n)
			}
		}
		if name == "ownershipFreeString" && releasedString(n) != nil && a.statements[n] == parent {
			return true
		}
		a.fail(n, "unexpected runtime call in allocation frame")
		return false
	}
	if borrowRuntimeCall(n) == "ownershipFree" {
		call := n.(*ir.CallExpr)
		if len(call.Args) != 0 && call.Args[0].Op() == ir.OSPTR {
			addr := call.Args[0].(*ir.UnaryExpr)
			if p, ok := addr.X.(*ir.Name); !ok || a.owners[p].def == nil {
				a.fail(n, "fixed slice release without a verified acquisition")
				return false
			}
		}
		if len(a.owners) != 0 && a.statements[n] != parent {
			a.fail(n, "release outside an audited statement list")
			return false
		}
	}
	if len(a.owners) != 0 {
		for _, init := range n.Init() {
			if !a.frameInitializer(init, n, parent) {
				a.fail(init, "unsupported allocation frame initializer")
				return false
			}
		}
		switch n.Op() {
		case ir.ORETURN, ir.OBREAK, ir.OCONTINUE, ir.OFALL, ir.OLABEL, ir.OBLOCK, ir.OIF, ir.OFOR, ir.ORANGE, ir.OSWITCH, ir.OSELECT:
			if a.statements[n] != parent {
				a.fail(n, "allocation frame control flow outside an audited statement list")
				return false
			}
		case ir.OINLCALL, ir.OGOTO, ir.OGO, ir.ODEFER, ir.OSEND, ir.ORECV, ir.OMAKECHAN, ir.OCLOSE:
			a.fail(n, "unverified control flow in allocation frame")
			return false
		}
	}
	if len(a.owners) != 0 {
		switch s := n.(type) {
		case *ir.Func:
			return a.children(n, s.Body)
		case *ir.BlockStmt:
			if checkedAcquisition(s) {
				as := s.List[0].(*ir.AssignStmt)
				owner := a.owners[as.X.(*ir.Name)]
				if owner.def == as && owner.fallible {
					return a.acquisition(s, parent)
				}
			}
			return a.children(n, s.List)
		case *ir.IfStmt:
			if refreshSlot(n, a.savedSlots) != nil {
				return true // verified as one operation by verifySliceSaves
			}
			if record := sliceRelease(n); record != nil && (a.records[record] != nil || a.savedSlots[record] != nil) {
				return true // flow matches the entire guarded release at its edge
			}
			return a.children(n, s.Body, s.Else)
		case *ir.SwitchStmt:
			if len(s.Compiled) != 0 || s.Tag != nil && !scalar(s.Tag.Type()) {
				a.fail(s, "invalid switch in allocation frame")
				return false
			}
		case *ir.CaseClause:
			if parent.Op() != ir.OSWITCH || s.Var != nil || len(s.Init()) != 0 || len(s.RTypes) != 0 {
				a.fail(s, "invalid case in allocation frame")
				return false
			}
			return a.children(n, s.Body)
		case *ir.ForStmt:
			return a.children(n, s.Body)
		case *ir.RangeStmt:
			return a.children(n, s.Body)
		}
	}
	if as, ok := n.(*ir.AssignStmt); ok {
		if p, ok := as.X.(*ir.Name); ok && a.owners[p].def == as {
			if _, seen := a.defined[p]; seen || a.statements[n] != parent {
				a.fail(n, "repeated or hidden allocation acquisition")
				return false
			}
			// The destination does not own the result while the right-hand
			// side or its statement initializers are still evaluating.
			for _, init := range as.Init() {
				if !a.uses(init, as) {
					return false
				}
			}
			src := a.moves[p]
			if src != nil && (!a.defined[src] || a.statements[a.owners[src].def] != parent) {
				a.fail(as, "pointer move requires a live owner in the same block")
				return false
			}
			if as.Y != nil && as.Y != src && !a.uses(as.Y, as) {
				return false
			}
			if src != nil {
				a.defined[src] = false
			}
			a.defined[p] = true
			return true
		}
	}
	if as, ok := n.(*ir.AssignStmt); ok {
		if p, ok := as.X.(*ir.Name); ok && a.localSlices[p] == as {
			if _, seen := a.defined[p]; seen || a.statements[as] != parent {
				a.fail(as, "invalid local slice declaration")
				return false
			}
			if !a.usesChildren(as) {
				return false
			}
			a.defined[p] = true
			return true
		}
		if v, root := frameViewBinding(as); root != nil && a.views[v].source == root {
			if _, seen := a.defined[v]; seen || !a.defined[root] || a.statements[as] != parent {
				a.fail(as, "invalid slice view declaration")
				return false
			}
			a.defined[v] = true
		}
	}
	if p, ok := n.(*ir.Name); ok && a.views[p].source != nil {
		if decl, ok := parent.(*ir.Decl); ok && decl.X == p {
			return true
		}
		valid := frameViewUse(p, parent) || a.viewSource(p, parent)
		if p.Type().IsPtr() {
			if bufferRecord(p.Type()) {
				call, ok := parent.(*ir.CallExpr)
				valid = ok && recordArgument(call, p)
			} else {
				def := p.Defn.(*ir.AssignStmt)
				valid = localBorrowUse(p, def, parent, nil) || nilOperand(parent) == p && lookupInput(def.Y) == a.views[p].source
			}
		}
		if !a.defined[p] || !a.defined[a.views[p].source] || a.owners[a.views[p].owner].def != nil && !a.defined[a.views[p].owner] || parent != p.Defn && !valid {
			a.fail(n, "invalid access to slice view")
			return false
		}
		return true
	}
	if x, ok := n.(*ir.Name); ok && a.selections[x] != nil {
		// An origin may be declared after the selector. Once that
		// origin has been acquired, no use can follow its retirement.
		for root := range a.selections[x].roots {
			if live, seen := a.defined[root]; seen && !live && a.owners[root].def != nil {
				a.fail(n, "selection outlives its backing allocation")
				return false
			}
		}
	}
	if root := frameViewRoot(n); (a.owners[root].def != nil || a.views[root].source != nil) && !frameViewUse(n, parent) && !a.viewSource(n, parent) {
		a.fail(n, "view of owned storage escapes")
		return false
	}
	if p, ok := n.(*ir.Name); ok && len(a.saves) != 0 && a.savedUse(p, parent) {
		return a.problem == ""
	}
	if p, ok := n.(*ir.Name); ok && a.records[p] != nil {
		if parent != a.records[p] {
			a.fail(n, "unexpected access to slice allocation record")
			return false
		}
	}
	if call, ok := n.(*ir.CallExpr); ok && call.Op() == ir.OAPPEND && rowSlice(call.Type()) {
		as, ok := parent.(*ir.AssignStmt)
		if !ok || as.Y != call || !verifiedRowAppend(call, typecheck.Target.OwnershipAppends[call]) || as.X != call.Args[0] {
			a.fail(n, "invalid row transfer")
			return false
		}
	}
	if call, ok := n.(*ir.CallExpr); ok && call.Op() == ir.OAPPEND && pointerSlice(call.Type()) {
		as, _ := parent.(*ir.AssignStmt)
		if pointerAppend(a.viewCaller, as, typecheck.Target.OwnershipAppends[call]) == nil || as.Y != call {
			a.fail(call, "invalid pointer slice transfer")
			return false
		}
	}
	if call, ok := n.(*ir.CallExpr); ok && len(a.owners) > 0 && call.Op() == ir.OAPPEND {
		as, ok := parent.(*ir.AssignStmt)
		if len(call.Args) == 0 {
			a.fail(n, "missing append owner")
			return false
		}
		p, named := call.Args[0].(*ir.Name)
		if named && !typecheck.Target.OwnershipHeapGrowth[call] {
			// flow checks transfers after visiting the complete body,
			// including growth on a backedge after an early return.
			a.stackGrowth.Add(p)
		}
		if !ok || !named || !selfAppend(as, p) || as.Y != call || a.storage[p] == nil {
			a.fail(n, "unverified append to owned slice")
			return false
		}
	}
	if p, ok := n.(*ir.Name); ok && a.owners[p].def != nil {
		if _, decl := parent.(*ir.Decl); !decl && !a.defined[p] {
			a.fail(n, "owner used before acquisition")
			return false
		}
		if as, ok := parent.(*ir.AssignListStmt); ok && len(a.saves) != 0 {
			for arg, b := range a.saves {
				if b.Owner == p && a.savedArgument(as, arg, p) {
					return true
				}
			}
		}
		if allowedFrameUse(p, parent, a.owners[p].def) || frameMapKey(p, parent, false) || a.viewSource(n, parent) {
			return true
		}
		a.fail(parent, "unsupported use of a fixed allocation owner")
		return false
	}
	switch n.Op() {
	case ir.OCALLFUNC, ir.OCALLMETH, ir.OCALLINTER, ir.OINLCALL:
		if n.Type() == nil {
			break
		}
		needsOwner := n.Type().IsSlice()
		if call, ok := n.(*ir.CallExpr); ok && a.viewCaller != nil && (needsOwner || n.Type().IsFuncArgStruct()) {
			if app, ok := parent.(*ir.CallExpr); ok && verifiedRowAppend(app, typecheck.Target.OwnershipAppends[app]) && app.Args[1] == n {
				needsOwner = false
			} else if proof, ok := typecheck.Target.OwnershipViews[call]; ok {
				delete(typecheck.Target.OwnershipViews, call)
				if !a.validViewCall(proof, a.viewCaller, call, parent) {
					a.fail(call, "invalid returned view binding")
					return false
				}
				needsOwner = false
			} else if n.Type().IsFuncArgStruct() && viewSource(call) != nil {
				a.fail(call, "unverified slice view tuple")
				return false
			}
		}
		if call, ok := n.(*ir.CallExpr); ok && n.Type().IsFuncArgStruct() && returnsOwnedSlice(directTarget(call)) {
			if ownedSliceTuple(a.tuple) != call || sliceCallInit(a.tuple.Rhs[0]) != parent {
				a.fail(n, "unbound tuple allocation")
				return false
			}
		}
		if len(a.owners) != 0 && n.Type().IsPtr() {
			call, ok := n.(*ir.CallExpr)
			if !ok {
				a.fail(n, "unsupported pointer call")
				return false
			}
			if elementLookup(directTarget(call)) {
				// The call must still define the view that the generation
				// audit follows until its last use.
				if !a.viewSource(call, parent) {
					a.fail(n, "unverified element loan in allocation frame")
					return false
				}
			} else if relaySource(call) != nil {
				if root := relayRoot(call); a.owners[root].def != nil && !borrowedRelayUse(n, parent) {
					if as, ok := parent.(*ir.AssignStmt); ok && movedPointer(as) == root && a.moves[as.X.(*ir.Name)] == root {
						break
					}
					a.fail(n, "pointer relay transfers a tracked owner")
					return false
				}
			} else {
				f, ok := call.Fun.(*ir.Name)
				needsOwner = ok && f.Class == ir.PFUNC && typecheck.Target.OwnershipSummaries[f.Func].Result == freshResult
				if !needsOwner {
					a.fail(n, "uncertified pointer call in allocation frame")
					return false
				}
			}
		}
		if !needsOwner {
			break
		}
		as, ok := parent.(*ir.AssignStmt)
		if !ok || as.Y != n {
			a.fail(n, "unbound allocation result")
			return false
		}
		p, ok := as.X.(*ir.Name)
		if ok && stringList(n.Type()) && typecheck.Target.OwnershipLists[a.viewCaller][p] == as {
			break // verified by verifyListResults
		}
		if !ok || a.owners[p].def != as {
			a.fail(n, "unverified allocation definition")
			return false
		}
	}
	if n.Op() == ir.OSPTR {
		if x := n.(*ir.UnaryExpr); x.X.Type().IsSlice() {
			if p, ok := x.X.(*ir.Name); ok && a.owners[p].def != nil {
				if call, ok := parent.(*ir.CallExpr); !ok || borrowRuntimeCall(call) != "ownershipFree" || len(call.Args) != 2 || call.Args[0] != n {
					a.fail(n, "fixed slice data escaped its release")
					return false
				}
			}
		}
	}
	if ret, ok := n.(*ir.ReturnStmt); ok && len(ret.Results) > 1 {
		prev := a.returning
		a.returning = ret
		defer func() { a.returning = prev }()
	}
	if as, ok := n.(*ir.AssignListStmt); ok && as.Op() == ir.OAS2 {
		if call := ownedSliceTuple(as); call != nil {
			for _, src := range frameSources(as) {
				p := src.owner
				if _, seen := a.defined[p]; seen || a.owners[p].def != as || a.statements[as] != parent {
					a.fail(as, "invalid tuple acquisition")
					return false
				}
			}
			// Only the declaration names the new owner. Evaluate the
			// call and verify all temporary bindings before publication.
			if block := sliceGuardBlock(as); block != nil && !a.registerStatements(as.Rhs[0], as.Rhs[0].Init()) {
				return false
			}
			prev := a.tuple
			a.tuple = as
			defer func() { a.tuple = prev }()
			for _, init := range as.Init() {
				if !a.uses(init, as) {
					return false
				}
			}
			for _, rhs := range as.Rhs {
				if !a.uses(rhs, as) {
					return false
				}
			}
			for i, dst := range as.Lhs {
				if !call.Fun.Type().Result(i).Type.IsSlice() && !a.uses(dst, as) {
					return false
				}
			}
			for _, src := range frameSources(as) {
				a.defined[src.owner] = true
			}
			return true
		}
		if a.defined != nil && viewTuple(as) != nil {
			for _, dst := range as.Lhs {
				p := tupleView(dst)
				if p == nil {
					continue
				}
				if _, seen := a.defined[p]; seen || !a.defined[a.views[p].source] || a.statements[as] != parent {
					a.fail(as, "invalid tuple view declaration")
					return false
				}
				a.defined[p] = true
			}
		}
		prev := a.tuple
		a.tuple = as
		defer func() { a.tuple = prev }()
	}
	return a.usesChildren(n)
}

// Deferred arguments must have the owner's exact type. A local view
// may instead change the slice name at its checked definition.
func (a *fixedAudit) savedHeader(arg, owner *ir.Name) bool {
	if types.Identical(arg.Type(), owner.Type()) {
		return true
	}
	def, ok := arg.Defn.(*ir.AssignStmt)
	return ok && a.views[arg].source == owner && directSliceView(def, arg, owner) && def.Y.Op() == ir.OCONVNOP
}

// savedUse recognizes the exact copies, transfers and calls that
// operate on a deferred header. No user variable names these slots.
func (a *fixedAudit) savedUse(p *ir.Name, parent ir.Node) bool {
	if b := a.saves[p]; b.Owner != nil {
		switch x := parent.(type) {
		case *ir.AssignStmt:
			if x.X == p && x.Y == nil && !x.Def && len(x.Init()) == 0 {
				return true
			}
		case *ir.AssignListStmt:
			if a.savedArgument(x, p, b.Owner) {
				return true
			}
		case *ir.CallExpr:
			if frameBorrowArg(x, p) {
				return true
			}
		}
		a.fail(p, "saved frame argument escapes its call")
		return true
	}
	if as, ok := parent.(*ir.AssignStmt); ok && a.records[p] != nil && len(as.Init()) == 0 && !as.Def {
		// verifySliceSaves checks the complete transfer and the
		// corresponding clear as one operation on every path.
		dst, _ := as.X.(*ir.Name)
		if a.savedSlots[dst] == p && as.Y == p {
			return true
		}
		if as.X == p && as.Y == nil {
			for _, record := range a.savedSlots {
				if record == p {
					return true
				}
			}
		}
	}

	return false
}

func (a *fixedAudit) savedArgument(as *ir.AssignListStmt, arg, owner *ir.Name) bool {
	if as.Op() != ir.OAS2 || len(as.Lhs) != len(as.Rhs) || a.owners[owner].def != nil && !a.defined[owner] {
		return false
	}
	for i, x := range as.Rhs {
		if x == owner {
			dst, _ := as.Lhs[i].(*ir.Name)
			if a.saves[dst].Owner != owner {
				return false
			}
		}
	}
	i := slices.Index(as.Lhs, ir.Node(arg))
	return i >= 0 && as.Rhs[i] == owner
}

func (a *fixedAudit) free(n ir.Node, p *ir.Name) bool {
	if p.Type().IsString() {
		return releasedString(n) == p
	}
	if p.Type().IsMap() {
		return mapRelease(n, p)
	}
	if record := a.storage[p]; record != nil {
		return sliceRelease(n) == record
	}
	return staticFree(n, p, a.owners[p].bytes)
}

// staticFree checks a direct ownershipFree call against a verified binding.
// Reconstruct the full snapshot saved before cleanup. The separate
// snapshot verifier checks that the result is never overwritten and
// no alias escapes on any path. Never transfer the source byte slice.
func (a *fixedAudit) returnedSnapshot(ret *ir.ReturnStmt, body ir.Nodes, index int) *ir.Name {
	if len(ret.Results) != a.viewCaller.Type().NumResults() {
		return nil
	}
	if len(ret.Init()) != 0 {
		return nil
	}
	result, ok := ret.Results[index].(*ir.Name)
	if !ok || result.Curfn != a.viewCaller || !result.Type().IsString() || !result.AutoTemp() && result.Class != ir.PPARAMOUT {
		return nil
	}
	for i := len(body) - 1; i >= 0; i-- {
		as, ok := body[i].(*ir.AssignStmt)
		if !ok || as.X != result {
			continue
		}
		src, ok := as.Y.(*ir.Name)
		if !ok || len(as.Init()) != 0 || !types.Identical(src.Type(), result.Type()) {
			return nil
		}
		root := stringOwner(a.viewCaller, src)
		if root == nil {
			return nil
		}
		if a.containers[root.Defn] != root && !slices.Contains(a.textTuples[root.Defn], root) {
			return nil
		}
		return root
	}
	return nil
}

// Neither the address nor the size may carry additional evaluation.
func staticFree(n ir.Node, p *ir.Name, bytes int64) bool {
	call, ok := n.(*ir.CallExpr)
	if !ok || !directFree(call) {
		return false
	}
	sig := call.Fun.Type()
	addr, size := call.Args[0], call.Args[1]
	if !validOwnedBytes(bytes) || sig.NumParams() != 2 || sig.NumResults() != 0 || !sig.Param(1).Type.IsUintptr() ||
		!types.Identical(sig.Param(0).Type, types.NewPtr(p.Type().Elem())) ||
		len(size.Init()) != 0 || !size.Type().IsUintptr() || bound(size, -1) != bytes {
		return false
	}
	if p.Type().IsPtr() {
		return addr == p
	}
	s, ok := addr.(*ir.UnaryExpr)
	return ok && s.Op() == ir.OSPTR && s.X == p && len(s.Init()) == 0 && types.Identical(s.Type(), sig.Param(0).Type)
}

// flow reports whether a list can fall through. A branch always leaves
// the same prefix of live owners as its siblings. A return retains none,
// and a loop edge retains exactly the prefix live at loop entry.
func (a *fixedAudit) flow(body ir.Nodes, live []*ir.Name, top bool) bool {
	entry := len(live)
	// Explicit map clears can precede compiler-generated cleanup. Only
	// the suffix immediately before an edge discharges live owners.
	firstFree := -1
	for i := 0; i < len(body); i++ {
		n := body[i]
		if a.problem != "" {
			return false
		}
		// Removing a displaced field or snapshot can leave newer owners
		// live. Preserve their relative order and their move slots.
		if p := a.early[n]; p != nil {
			slot := slices.Index(live, p)
			rows := rowSlice(p.Type())
			if firstFree >= 0 || slot < entry || rows && (i+1 == len(body) || !a.rowRelease(p, n, body[i+1])) || !rows && !a.free(n, p) {
				a.fail(n, "early release outside its live interval")
				return false
			}
			if rows {
				i++ // Elements and backing storage form a single obligation.
			}
			delete(a.early, n)
			live = slices.Delete(live, slot, slot+1)
			if a.slots != nil {
				delete(a.slots, p)
				for j := slot; j < len(live); j++ {
					a.slots[live[j]] = j
				}
			}
			continue
		}
		// A last-use drop can retire a snapshot local to this block.
		// Drops of outer owners belong to an exit sequence and must
		// be checked with the entire suffix by releases.
		str := releasedString(n)
		if str != nil && firstFree < 0 && len(live) > entry && live[len(live)-1] == str {
			live = live[:len(live)-1]
			continue
		}
		if str != nil || borrowRuntimeCall(n) == "ownershipFree" || borrowRuntimeCall(n) == "ownershipDropRows" || sliceRelease(n) != nil {
			if firstFree < 0 {
				firstFree = i
			}
			continue
		}
		if firstFree >= 0 && n.Op() != ir.OCLEAR && n.Op() != ir.ORETURN && n.Op() != ir.OBREAK && n.Op() != ir.OCONTINUE {
			a.fail(n, "allocation released before exit")
			return false
		}
		// A failed acquisition returns before the pending slot owns
		// anything. Audit that exit against the incoming live prefix.
		acquisition := a.acquisitions[n]
		if acquisition != nil {
			guard := n.(*ir.BlockStmt).List[1].(*ir.IfStmt)
			if a.flow(guard.Body, live, false) {
				a.fail(guard, "failed acquisition rejoins normal control flow")
				return false
			}
			n = acquisition
		}
		switch s := n.(type) {
		case *ir.AssignStmt:
			if container := a.containers[s]; container != nil {
				live = append(live, container)
			} else if p, ok := s.X.(*ir.Name); ok && a.owners[p].def == s {
				if a.owners[p].fallible && acquisition != s {
					a.fail(s, "missing pointer acquisition guard")
					return false
				}
				if guard := a.owners[p].sizeGuard; guard != nil && (i == 0 || body[i-1] != guard ||
					len(s.Init()) != 1 || s.Init()[0] != a.records[a.storage[p]]) {
					a.fail(s, "slice size guard separated from allocation")
					return false
				}
				if src := a.moves[p]; src != nil {
					slot, ok := a.slots[src]
					if !ok || slot < entry || slot >= len(live) || live[slot] != src {
						a.fail(s, "move without a live allocation")
						return false
					}
					live[slot] = p
					a.slots[p] = slot
				} else {
					if a.slots != nil {
						a.slots[p] = len(live)
					}
					live = append(live, p)
				}
			}
		case *ir.BlockStmt:
			if !a.flow(s.List, live, false) {
				return false
			}
		case *ir.IfStmt:
			if refreshSlot(s, a.savedSlots) != nil {
				continue
			}
			left := a.flow(s.Body, live, false)
			right := a.flow(s.Else, live, false)
			if !left && !right {
				return false
			}
		case *ir.SwitchStmt:
			if !a.switchFlow(s, live) {
				return false
			}
		case *ir.ForStmt:
			a.loop(s.Label, s.Body, live)
		case *ir.RangeStmt:
			a.loop(s.Label, s.Body, live)
		case *ir.AssignListStmt:
			if a.rotations[s] {
				for _, x := range s.Lhs {
					if !slices.Contains(live, x.(*ir.Name)) {
						a.fail(s, "rotation without a live allocation")
						return false
					}
				}
				delete(a.rotations, s)
				continue
			}
			if container := a.containers[s]; container != nil {
				live = append(live, container)
			}
			live = append(live, a.textTuples[s]...)
			if block := sliceGuardBlock(s); block != nil && ownedSliceTuple(s) != nil {
				guard := block.List[1].(*ir.IfStmt)
				if a.flow(guard.Body, live, false) {
					a.fail(guard, "failed slice call rejoins normal control flow")
					return false
				}
			}
			for _, src := range frameSources(s) {
				if a.owners[src.owner].def == s {
					live = append(live, src.owner)
				}
			}
		case *ir.Decl, *ir.AssignOpStmt, *ir.CallExpr, *ir.LabelStmt:
			// These statements have no control-flow successors of their own.
		case *ir.BinaryExpr:
			if s.Op() != ir.OCOPY || !view(s.X.Type()) {
				a.fail(n, "unsupported binary statement in allocation frame")
			}
		case *ir.UnaryExpr:
			if s.Op() != ir.OCLEAR || !localMapType(s.X.Type()) && (firstFree >= 0 || !view(s.X.Type())) {
				a.fail(n, "unsupported unary statement in allocation frame")
			}
		case *ir.BranchStmt:
			t := a.branch(s)
			if t == nil || len(s.Init()) != 0 || t.entry > len(live) {
				a.fail(n, "invalid branch in allocation frame")
				return false
			}
			t.broke = t.broke || s.Op() == ir.OBREAK
			a.releases(body[:i], live[t.entry:], firstFree, n)
			return false
		case *ir.ReturnStmt:
			var transferred ir.NameSet
			if returnsOwnedSlice(a.viewCaller) {
				var ok bool
				transferred, ok = a.returnedSlices(s)
				if !ok {
					a.fail(s, "unverified slice result")
					return false
				}
			} else if text := ownedText(a.viewCaller); text != nil {
				for j := range text {
					if !text.owns(j) {
						continue
					}
					p := a.returnedSnapshot(s, body[:i], j)
					if p == nil || transferred.Has(p) {
						a.fail(s, "unverified snapshot transfer")
						return false
					}
					transferred.Add(p)
				}
			}
			if len(transferred) > 0 {
				// Other paths share the live prefix. Remove all transferred roots
				// in one pass without disturbing the order of surviving obligations.
				prior := len(live)
				live = slices.DeleteFunc(slices.Clone(live), transferred.Has)
				if prior-len(live) != len(transferred) {
					a.fail(s, "unverified result transfer")
					return false
				}
			}
			a.releases(body[:i], live, firstFree, n)
			if len(live) >= 2 && len(a.containers) == 0 && len(a.textTuples) == 0 && len(a.storage) == 0 && len(s.Results) == 1 && i == len(body)-1 {
				if block, ok := a.statements[s].(*ir.BlockStmt); ok {
					a.recordReturn(block, s.Results[0], live)
				}
			}
			if len(live) != 0 && !returnsOwnedSlice(a.viewCaller) {
				if len(s.Init()) != 0 {
					a.fail(s, "return initializer after release")
				}
				for i, v := range s.Results {
					// A failure edge returns zero values and a failure
					// bit. Literal scalars cannot read released storage.
					if v.Op() == ir.OLITERAL && scalar(v.Type()) && len(v.Init()) == 0 || borrowedResultHeader(a.viewCaller, i, v) {
						continue
					}
					p, ok := v.(*ir.Name)
					static := i >= len(s.Results)-2 && v.Type() == types.Types[types.TSTRING] && a.staticErrorPair(s)
					if !ok || (!p.AutoTemp() && p.Class != ir.PPARAMOUT) || !scalar(p.Type()) && transferred == nil && !static {
						a.fail(s, "return reads storage after release")
					}
				}
				a.exits++
			}
			return false
		default:
			a.fail(n, "unsupported allocation frame control flow")
			return false
		}
	}
	if len(body) > 0 {
		a.releases(body, live[entry:], firstFree, body[len(body)-1])
	}
	if top && len(live) != entry {
		a.exits++
	}
	return true
}

// Independently reconstruct branch destinations from the nesting
// of the lowered statements. The entry prefix includes any switch
// or loop initializer but excludes allocations in the body.
type frameTarget struct {
	label       *types.Sym
	entry       int
	loop, broke bool
}

func (a *fixedAudit) branch(s *ir.BranchStmt) *frameTarget {
	if s.Op() != ir.OBREAK && s.Op() != ir.OCONTINUE {
		return nil
	}
	for i := len(a.targets) - 1; i >= 0; i-- {
		t := &a.targets[i]
		if s.Label != nil && t.label != s.Label {
			continue
		}
		if s.Op() == ir.OBREAK || t.loop {
			return t
		}
		if s.Label != nil {
			return nil
		}
	}
	return nil
}

func (a *fixedAudit) loop(label *types.Sym, body ir.Nodes, live []*ir.Name) {
	a.targets = append(a.targets, frameTarget{label: label, entry: len(live), loop: true})
	a.flow(body, live, false)
	a.targets = a.targets[:len(a.targets)-1]
}

// The row headers must remain readable until all elements are freed.
func (a *fixedAudit) rowRelease(p *ir.Name, first, second ir.Node) bool {
	return a.storage[p] != nil && elementRelease(first, p) && sliceRelease(second) == a.storage[p]
}

// releases matches an edge against the exact reverse order of outstanding
// obligations. firstFree prevents skipping a duplicate release before the
// matched suffix. An ordinary clear may be repeated and reused by the user.
func (a *fixedAudit) releases(body ir.Nodes, live []*ir.Name, firstFree int, at ir.Node) {
	// Saved records have path-dependent lifetimes. Their guards
	// were verified on the forward graph. Match every remaining
	// release against the ordinary frame stack without reordering.
	end := len(body)
	skipSaved := func() {
		if len(a.savedSlots) == 0 || firstFree < 0 {
			return
		}
		for end > firstFree && a.savedSlots[sliceRelease(body[end-1])] != nil {
			end--
		}
	}
	for _, p := range live {
		skipSaved()
		if end == 0 {
			a.fail(at, "incorrect release count at scope exit")
			return
		}
		end--
		if !a.free(body[end], p) {
			a.fail(body[end], "incorrect release address, order or size")
			return
		}
		if rowSlice(p.Type()) {
			if end == 0 || !elementRelease(body[end-1], p) {
				a.fail(at, "missing element release before row storage")
				return
			}
			end--
		}
	}
	skipSaved()
	if firstFree >= 0 && firstFree < end {
		a.fail(at, "incorrect release count at scope exit")
	}
}

func (a *fixedAudit) switchFlow(n *ir.SwitchStmt, live []*ir.Name) bool {
	index := len(a.targets)
	a.targets = append(a.targets, frameTarget{label: n.Label, entry: len(live)})
	hasDefault, reachesEnd := false, false
	for i, clause := range n.Cases {
		hasDefault = hasDefault || len(clause.List) == 0
		// Verify all case-local releases before the branch. The
		// following case has a direct dispatch edge too, so it
		// always starts with the original outer obligations.
		body, branch := switchBody(n.Cases, i)
		if a.flow(body, live, false) && branch == nil {
			reachesEnd = true
		}
	}
	broke := a.targets[index].broke
	a.targets = a.targets[:index]
	return !hasDefault || reachesEnd || broke
}

func (a *fixedAudit) reassigned(p *ir.Name) bool {
	if a.oracle == nil {
		a.oracle = new(ir.ReassignOracle)
		a.oracle.Init(a.viewCaller)
	}
	return a.oracle.Reassigned(p)
}
