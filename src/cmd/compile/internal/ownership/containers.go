// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// containersIn reconstructs allocation obligations from the local maps and
// append sites that walk and SSA will lower, independently of checker.heap.
func (a *fixedAudit) containersIn(pkg *ir.Package, fn *ir.Func, calls map[ir.OwnershipResult]ir.OwnershipFrameCall) {
	a.containers = make(map[ir.Node]*ir.Name)
	// The snapshot verifier checks all reads and transfers. Recover
	// the storage owners here too so releases of strings, maps and
	// fixed allocations must agree on a single acquisition order.
	for _, p := range fn.Dcl {
		if p.Class != ir.PAUTO || !p.Type().IsString() {
			continue
		}
		if as, ok := p.Defn.(*ir.AssignListStmt); ok {
			if owners := tupleTextOwners(as); len(owners) > 0 && owners[0] == p {
				if a.textTuples == nil {
					a.textTuples = make(map[ir.Node][]*ir.Name)
				}
				a.textTuples[as] = owners
			}
			continue
		}
		as, ok := p.Defn.(*ir.AssignStmt)
		if !ok || as.X != p || !as.Def || as.Y == nil {
			continue
		}
		switch x := as.Y.(type) {
		case *ir.AddStringExpr:
			if pkg.OwnershipConcats[x] > 0 {
				a.containers[as] = p
			}
		case *ir.ConvExpr:
			if pkg.OwnershipStringSnapshots[x].Source != nil {
				a.containers[as] = p
			}
		case *ir.CallExpr:
			if ownsString(directTarget(x)) {
				a.containers[as] = p
			}
		}
	}
	for _, p := range pkg.OwnershipMaps[fn] {
		// Borrowed tables participate in the key audit, but their
		// storage must never enter this frame's cleanup list.
		if p.Class == ir.PPARAM {
			if i := rangeParam(fn, p); i < 0 || mapFormal(fn, fn.Type().Param(i)) != p {
				a.fail(p, "invalid map loan")
				return
			}
			continue
		}
		if pkg.OwnershipNilMaps[p] {
			// A nil argument may be a synthesized zero descriptor.
			// Never discard an actual allocation as an empty map.
			as, ok := p.Defn.(*ir.AssignStmt)
			if p.Class != ir.PAUTO || p.Curfn != fn || !BorrowableMapType(p.Type()) ||
				p.Addrtaken() || p.IsClosureVar() || p.Defn != nil && (!ok || !as.Def || as.X != p || as.Y != nil) {
				a.fail(p, "invalid nil map")
				return
			}
			continue
		}
		if p.Type().Key().IsBoolean() {
			continue // both slots are in the stack frame
		}
		as, ok := p.Defn.(*ir.AssignStmt)
		if !ok || as.X != p || as.Y == nil || as.Y.Op() != ir.OMAKEMAP || p.Curfn != fn {
			a.fail(p, "invalid map acquisition")
			return
		}
		a.containers[as] = p
	}
	if len(pkg.OwnershipAppends) == 0 && len(calls) == 0 {
		return
	}
	a.storage = make(map[*ir.Name]*ir.Name)
	records := make(map[*ir.Name]*ir.Name)
	a.records = make(map[*ir.Name]*ir.AssignStmt)
	register := func(n ir.Node, p, record *ir.Name) {
		if p == nil || record == nil || record.Curfn != fn || !record.AutoTemp() ||
			a.storage[p] != nil && a.storage[p] != record || records[record] != nil && records[record] != p {
			a.fail(n, "inconsistent slice allocation record")
			return
		}
		a.storage[p] = record
		records[record] = p
	}
	var walk nodeWalk
	walk.visit = func(n ir.Node) bool {
		if as, ok := n.(*ir.AssignStmt); ok {
			if call := sliceMoveCall(as); call != nil {
				dst, _ := as.X.(*ir.Name)
				register(as, dst, pkg.OwnershipAppends[call])
				// A zero declaration can have no other operation
				// connecting the source to its allocation record.
				if len(call.Args) == 4 {
					src := sliceTransferOwner(call.Args[0])
					if ref, ok := call.Args[1].(*ir.AddrExpr); ok {
						record, _ := ref.X.(*ir.Name)
						register(as, src, record)
					}
				}
			}
			return walk.children(n)
		}
		call, ok := n.(*ir.CallExpr)
		if !ok || borrowRuntimeCall(call) == "ownershipMoveSlice" || call.Op() != ir.OAPPEND && !cloneCallee(call) && !ownedSliceCall(call) && pkg.OwnershipSliceMakes[call] == nil && pkg.OwnershipAppends[call] == nil {
			return walk.children(n)
		}
		// A direct clone transfers its storage to the row append.
		// The clone itself has no independent slot in the frame.
		if app, ok := walk.parent.(*ir.CallExpr); ok && verifiedRowAppend(app, pkg.OwnershipAppends[app]) && app.Args[1] == call {
			return walk.children(n)
		}
		if call.Type() != nil && call.Type().IsFuncArgStruct() && ownedSliceCall(call) {
			for i, f := range call.Fun.Type().Results() {
				if f.Type.IsSlice() {
					fact := calls[ir.OwnershipResult{Call: call, Index: i}]
					register(call, fact.Owner, fact.Storage)
				}
			}
			return walk.children(n)
		}
		p := calls[ir.OwnershipResult{Call: call}].Owner
		if borrowRuntimeCall(call) == "ownershipSendSlice" && len(call.Args) == 4 {
			// A sent nil slice can have no acquiring or growing call.
			p = sliceTransferOwner(call.Args[1])
		} else if call.Op() == ir.OAPPEND {
			if len(call.Args) == 0 {
				a.fail(call, "missing append owner")
				return walk.children(n)
			}
			p, _ = call.Args[0].(*ir.Name)
		}
		register(call, p, pkg.OwnershipAppends[call])
		return walk.children(n)
	}
	for _, stmt := range fn.Body {
		walk.visit(stmt)
	}
	var saved map[*ir.AssignStmt]bool
	ir.VisitList(fn.Body, func(n ir.Node) {
		if as, ok := n.(*ir.AssignListStmt); ok {
			for _, src := range frameSources(as) {
				p := src.owner
				if a.owners[p].def != as || !a.recordInitializer(as, p, records) {
					a.fail(as, "uninitialized tuple allocation record")
				}
			}
			return
		}
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return
		}
		p, ok := as.X.(*ir.Name)
		if !ok || a.storage[p] == nil || sliceMoveCall(as) != nil || as.Y != nil && as.Y.Op() == ir.OAPPEND {
			return
		}
		// Restoring a proved prefix preserves both the base and the
		// capacity. Reconstruct the proof from the audited body.
		if saved == nil && savedLength(fn, as) != nil {
			saved = savedPrefixes(fn)
		}
		if selfReset(as, p) || saved[as] || selfPrefix(as, p) && as.Y.(*ir.SliceExpr).Bounded() {
			return
		}
		// The slice optimizer can adjust capacity just before a header
		// is copied into a deferred argument. BorrowFrame keeps the
		// existing storage and does not initialize a new record.
		if move, ok := as.Y.(*ir.MoveToHeapExpr); ok && move.BorrowFrame && !move.PreserveCapacity &&
			move.Slice == p && !as.Def && len(as.Init()) == 0 && len(move.Init()) == 0 && types.Identical(move.Type(), p.Type()) {
			return
		}
		if a.recordInitializer(as, p, records) {
			if a.owners[p].def != as {
				a.containers[as] = p
			}
			return
		}
		a.fail(as, "uninitialized slice allocation record")
	})
	for _, p := range records {
		a.fail(p, "missing slice acquisition")
	}
}

// Each allocation needs exactly one zeroed record in its declaration.
func (a *fixedAudit) recordInitializer(as ir.Node, p *ir.Name, records map[*ir.Name]*ir.Name) bool {
	record := a.storage[p]
	for _, init := range as.Init() {
		if zero, ok := init.(*ir.AssignStmt); ok && zero.X == record && zero.Y == nil && len(zero.Init()) == 0 {
			if a.records[record] != nil || records[record] != p {
				return false
			}
			a.records[record] = zero
		}
	}
	if records[record] != p || a.records[record] == nil {
		return false
	}
	delete(records, record)
	return true
}

// A direct runtime operation must have no deferred execution or hidden evaluation.
func plainRuntimeCall(call *ir.CallExpr, name string, nargs int) bool {
	return borrowRuntimeCall(call) == name && len(call.Init()) == 0 && len(call.Args) == nargs &&
		!call.GoDefer && !call.IsDDD && !call.Reshape && call.RType == nil && call.DeferAt == nil &&
		len(call.KeepAlive) == 0 && len(call.Fun.Init()) == 0
}

func directFree(call *ir.CallExpr) bool {
	return plainRuntimeCall(call, "ownershipFree", 2)
}

// sliceRelease recognizes the exact guarded release emitted by dropSlice.
// A nil base denotes a slice still backed by its original stack array.
func sliceRelease(n ir.Node) *ir.Name {
	guard, ok := n.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Body) != 1 || len(guard.Else) != 0 {
		return nil
	}
	test, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.ONE || !plainNil(test.Y) || len(test.Init()) != 0 {
		return nil
	}
	call, ok := guard.Body[0].(*ir.CallExpr)
	if !ok || !directFree(call) {
		return nil
	}
	base, ok := call.Args[0].(*ir.SelectorExpr)
	size, sized := call.Args[1].(*ir.SelectorExpr)
	if !ok || !sized || test.X != base || base.Op() != ir.ODOT || size.Op() != ir.ODOT ||
		len(base.Init()) != 0 || len(size.Init()) != 0 || base.X != size.X {
		return nil
	}
	record, ok := base.X.(*ir.Name)
	if !ok || !record.AutoTemp() || !record.Type().IsStruct() || record.Type().NumFields() != 2 ||
		base.Selection != record.Type().Field(0) || size.Selection != record.Type().Field(1) ||
		!types.Identical(base.Type(), types.NewPtr(types.Types[types.TUINT8])) || !size.Type().IsUintptr() {
		return nil
	}
	return record
}

// resetBase recognizes s[:0]. It preserves both the storage base and
// capacity and cannot panic or evaluate any other expression.
func resetBase(n ir.Node) ir.Node {
	s, ok := n.(*ir.SliceExpr)
	if !ok || s.Op() != ir.OSLICE || len(s.Init()) != 0 || s.Low != nil || s.Max != nil || s.High == nil || !integerLiteral(s.High, 0) {
		return nil
	}
	return s.X
}

// A prefix changes only the length. The base and capacity still
// describe the very same allocation. Bounds are checked separately.
func slicePrefix(v *ir.SliceExpr) bool {
	return v.Op() == ir.OSLICE && v.Max == nil && len(v.Init()) == 0 &&
		(v.Low == nil || len(v.Low.Init()) == 0 && integerLiteral(v.Low, 0)) &&
		v.High != nil && len(v.High.Init()) == 0 && types.Identical(v.Type(), v.X.Type())
}

func selfPrefix(as *ir.AssignStmt, p *ir.Name) bool {
	return len(as.Init()) == 0 && prefixStore(as, p)
}

// prefixStore describes the store alone. Callers that have not yet
// checked the initializer must use selfPrefix.
func prefixStore(as *ir.AssignStmt, p *ir.Name) bool {
	v, ok := as.Y.(*ir.SliceExpr)
	return ok && as.X == p && v.X == p && !as.Def && slicePrefix(v)
}

// A reset changes only the length. The existing allocation record
// still describes the storage that must be released.
func selfReset(as *ir.AssignStmt, p *ir.Name) bool {
	return as.X == p && !as.Def && len(as.Init()) == 0 && view(p.Type()) &&
		resetBase(as.Y) == p && types.Identical(as.Y.Type(), p.Type())
}

func selfAppend(as *ir.AssignStmt, p *ir.Name) bool {
	call, ok := as.Y.(*ir.CallExpr)
	return ok && call.Op() == ir.OAPPEND && (!call.IsDDD || len(call.Args) == 2) && len(call.Args) > 0 && call.Args[0] == p && as.X == p
}

// Only the two field stores generated by adoptStorage may seed a record.
// Verify their position immediately after acquisition in children.
func (a *fixedAudit) validAdoption(n ir.Node, p *ir.Name) bool {
	bytes := a.owners[p].bytes
	if bytes == 0 {
		// An empty clone owns no backing array. The zeroed record
		// must remain untouched on both nil and non-nil empty results.
		guard, ok := n.(*ir.IfStmt)
		if !ok || len(guard.Init()) != 0 || len(guard.Body) != 1 || len(guard.Else) != 0 {
			return false
		}
		test, ok := guard.Cond.(*ir.BinaryExpr)
		if !ok || test.Op() != ir.ONE || len(test.Init()) != 0 || !sliceCapacity(test.X, p) || !integerLiteral(test.Y, 0) {
			return false
		}
		n = guard.Body[0]
	}
	as, ok := n.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Init()) != 0 || len(as.Lhs) != 2 || len(as.Rhs) != 2 {
		return false
	}
	record := a.storage[p]
	if !record.Type().IsStruct() || record.Type().NumFields() != 2 {
		return false
	}
	for i, dst := range as.Lhs {
		field, ok := dst.(*ir.SelectorExpr)
		if !ok || field.Op() != ir.ODOT || field.X != record || len(field.Init()) != 0 || field.Selection != record.Type().Field(i) {
			return false
		}
	}
	addr, size := as.Rhs[0], as.Rhs[1]
	if len(addr.Init()) != 0 || len(size.Init()) != 0 || !size.Type().IsUintptr() ||
		!types.Identical(addr.Type(), types.NewPtr(types.Types[types.TUINT8])) {
		return false
	}
	if bytes != 0 {
		if bound(size, -1) != bytes {
			return false
		}
	} else {
		mul, ok := size.(*ir.BinaryExpr)
		if !ok || mul.Op() != ir.OMUL || len(mul.Y.Init()) != 0 || bound(mul.Y, -1) != p.Type().Elem().Size() {
			return false
		}
		cap, ok := mul.X.(*ir.ConvExpr)
		if !ok || cap.Op() != ir.OCONVNOP && cap.Op() != ir.OCONV || len(cap.Init()) != 0 || !cap.Type().IsUintptr() || !sliceCapacity(cap.X, p) {
			return false
		}
	}
	if addr.Op() == ir.OCONVNOP {
		addr = addr.(*ir.ConvExpr).X
	}
	x, ok := addr.(*ir.UnaryExpr)
	return ok && x.Op() == ir.OSPTR && x.X == p && len(x.Init()) == 0 && types.Identical(x.Type(), types.NewPtr(p.Type().Elem()))
}

func sliceCapacity(n ir.Node, p *ir.Name) bool {
	v, ok := n.(*ir.UnaryExpr)
	return ok && v.Op() == ir.OCAP && v.X == p && len(v.Init()) == 0
}
