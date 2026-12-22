// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A zero-declared owner has no defining expression. Its declaration
// is also the point at which the allocation record starts empty.
func emptySliceSlot(fn *ir.Func, as *ir.AssignStmt, t *types.Type) *ir.Name {
	x := declareOwnerSlot(fn, as, t)
	x.Defn = nil
	as.X = x
	return x
}

// Keep acquisition separate from the commit. The previous header
// stays valid through argument evaluation and all exceptional exits.
func stageSliceStores(fn *ir.Func, plan *ownerSlotPlan) ir.NameSet {
	var parallel ir.NameSet
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		if as, ok := n.(*ir.AssignListStmt); ok {
			return stageParallelSlices(fn, as, &parallel)
		}
		as, ok := n.(*ir.AssignStmt)
		if !ok || as.Def || as.Y == nil || len(as.Init()) != 0 || len(as.Y.Init()) != 0 {
			return nil
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() || !fixedSlice(x.Type()) {
			return nil
		}
		switch y := as.Y.(type) {
		case *ir.NilExpr:
			// A synthetic retirement has the same shape as a nil
			// store, but ends the slot itself and cannot be rewritten.
			if plan != nil && plan.drops[as] != nil {
				return nil
			}
		case *ir.MakeExpr:
			if !frameMake(y, true) {
				return nil
			}
		case *ir.CallExpr:
			if _, fixed := fixedCallee(y); !fixed && !cloneCallee(y) && !ownedSliceCall(y) {
				return nil
			}
		default:
			return nil
		}
		return stageSliceStore(fn, as)
	})
	return parallel
}

func stageSliceStore(fn *ir.Func, as *ir.AssignStmt) ir.Nodes {
	x := as.X.(*ir.Name)
	temp := ir.NewAssignStmt(as.Pos(), nil, as.Y)
	if plainNil(as.Y) {
		temp.Y = nil
		as.Y = emptySliceSlot(fn, temp, x.Type())
	} else {
		as.Y = bindOwnerSlot(fn, temp, x.Type())
	}
	return ir.Nodes{ir.NewBlockStmt(as.Pos(), ir.Nodes{typecheck.Stmt(temp), as})}
}

// An outer slot cannot borrow an allocation from a nested scope.
// Give both endpoints independent records before selecting stack or
// heap storage. Ordinary copies within a scope can still be loans.
func planSliceStores(fn *ir.Func, private map[*ir.Name]bool, transferred *ir.NameSet) bool {
	var outer lexicalScope
	decl := make(map[*ir.Name]*lexicalScope)
	var projected map[ir.Node]bool
	var loans map[*ir.Name]*joinedLoan
	planned := false
	found := false
	outer.walk(fn.Body, func(n ir.Node, scope *lexicalScope) {
		x, rhs := frameBinding(n)
		if x == nil || x.Class != ir.PAUTO || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() || !fixedSlice(x.Type()) {
			return
		}
		if x.Defn == n || rhs == nil && zeroSliceLocal(x) && recordDecl(n.(ir.Stmt), x) {
			decl[x] = scope
			return
		}
		as, ok := n.(*ir.AssignStmt)
		if !ok || decl[x] == nil {
			return
		}
		y := sliceStoreSource(as)
		if y == nil || decl[y] == nil || !decl[x].contains(decl[y]) {
			return
		}
		// A selector can start empty or with a borrowed header. Keep
		// its bindings intact when the source outlives the selector.
		if sliceHeaderSource(x) != nil {
			return
		}
		if decl[x] == decl[y] && zeroSliceLocal(x) && !transferred.Has(x) {
			// A zero declaration is ambiguous until we see its uses.
			// Prefer a loan when every selected origin remains valid.
			// Check it again against the final frame after lowering.
			if !planned {
				loans = inferJoinedLoans(fn, nil, nil, frameBindings(fn, nil, *transferred))
				planned = true
			}
			if loans[x] != nil {
				return
			}
		}
		if _, ok := as.Y.(*ir.SliceExpr); ok {
			if projected == nil {
				projected = make(map[ir.Node]bool)
			}
			projected[as] = true
		}
		transferred.Add(x)
		transferred.Add(y)
		private[x], private[y] = true, true
		found = true
	})
	// Only a move needs a separate header at the commit point.
	// Preserve the original expressions for joined borrow inference.
	if len(projected) != 0 {
		ir.WithFunc(fn, func() {
			rewriteStatements(fn, func(n ir.Node) ir.Nodes {
				if projected[n] {
					delete(projected, n)
					return stageSliceStore(fn, n.(*ir.AssignStmt))
				}
				return nil
			})
		})
	}
	return found
}

func sliceStoreSource(as *ir.AssignStmt) *ir.Name {
	dst, ok := as.X.(*ir.Name)
	if !ok || as.Def || len(as.Init()) != 0 || dst.Type() == nil || !fixedSlice(dst.Type()) {
		return nil
	}
	if as.Y == nil || !types.Identical(dst.Type(), as.Y.Type()) {
		return nil
	}
	src := sliceTransferOwner(as.Y)
	if src == dst {
		return nil
	}
	return src
}

func (c *checker) moveSlice(as *ir.AssignStmt, dst, src *ir.Name) ir.Node {
	if !c.sliceHeader(as.Y, src) {
		reject(as, "slice replacement requires a current view of the source")
		return as
	}
	header := as.Y.(*ir.Name)
	// The source must be initialized on every incoming edge. The
	// destination only needs a reserved record, since committing the
	// move drops its old allocation precisely on paths that kept it.
	depth := c.live[dst]
	if depth == 0 {
		depth = c.slotDepth[dst]
	}
	if depth <= 0 || c.live[src] <= 0 {
		reject(as, "slice transfer requires an initialized source and a reserved destination")
		return as
	}
	for _, x := range []*ir.Name{src, dst} {
		if !c.independentSlot(x) || !c.resultSlices.Has(x) || c.frame[x] == nil ||
			c.growing[x] == nil || c.retainedSlices[x] || c.pinned[x] || c.observed[x] || !slices.Contains(c.heap, x) {
			reject(as, "slice replacement requires independent live allocations")
			return as
		}
		for _, loop := range c.loops {
			if loop.rangeRoot == x {
				reject(as, "cannot replace a slice borrowed by range")
				return as
			}
		}
	}
	if _, _, ok := c.move(as, src); !ok {
		return as
	}
	from, to := c.growing[src], c.growing[dst]
	elem := dst.Type().Elem()
	pos := as.Pos()
	fn := typecheck.LookupRuntime("ownershipMoveSlice", elem, from.Type(), to.Type(), elem)
	call := typecheck.Call(pos, fn, ir.Nodes{header, typecheck.NodAddr(from), typecheck.NodAddr(to), ir.NewUintptr(pos, elem.Size())}, false).(*ir.CallExpr)
	recordSliceStorage(call, to)
	as.Y = call
	c.live[dst] = depth
	c.setExtent(dst, extent{})
	c.scopedLength(dst, c.extents[header].length)
	return as
}

// Recover the source and destination from the final assignment. The
// allocation records must be the ones installed at their declarations.
func validSliceMove(as *ir.AssignStmt, call *ir.CallExpr, storage map[*ir.Name]*ir.Name) bool {
	dst, ok := as.X.(*ir.Name)
	if !ok || as.Def || len(as.Init()) != 0 || as.Y != call || !plainRuntimeCall(call, "ownershipMoveSlice", 4) {
		return false
	}
	header, ok := call.Args[0].(*ir.Name)
	if !ok {
		return false
	}
	src := sliceTransferOwner(header)
	if src == nil || src == dst || !fixedSlice(dst.Type()) || !types.Identical(src.Type(), dst.Type()) || !types.Identical(call.Type(), dst.Type()) ||
		storage[src] == storage[dst] || typecheck.Target.OwnershipAppends[call] != storage[dst] {
		return false
	}
	for i, x := range []*ir.Name{src, dst} {
		addr, ok := call.Args[i+1].(*ir.AddrExpr)
		if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || storage[x] == nil || addr.X != storage[x] || storage[x].Esc() == ir.EscHeap {
			return false
		}
	}
	width := call.Args[3]
	return len(width.Init()) == 0 && width.Type().IsUintptr() && integerLiteral(width, src.Type().Elem().Size())
}

func (a *fixedAudit) moveSlice(as *ir.AssignStmt, parent ir.Node, call *ir.CallExpr) bool {
	if !validSliceMove(as, call, a.storage) || a.statements[as] != parent || parent == nil || a.transfers[as] != nil {
		return false
	}
	src := a.sliceHeader(call.Args[0])
	if src == nil || !a.defined[call.Args[0].(*ir.Name)] {
		return false
	}
	for _, x := range []*ir.Name{src, as.X.(*ir.Name)} {
		if !a.defined[x] || a.owners[x].def == nil || a.stackGrowth.Has(x) {
			return false
		}
	}
	if a.transfers == nil {
		a.transfers = make(map[ir.Node]*ir.Name)
	}
	a.transfers[as] = src
	return true
}

func sliceMoveCall(as *ir.AssignStmt) *ir.CallExpr {
	if call, ok := as.Y.(*ir.CallExpr); ok && borrowRuntimeCall(call) == "ownershipMoveSlice" {
		return call
	}
	return nil
}

// Distinct local sources and destinations form disjoint paths and
// cycles. All operands are names, so no user expression can observe
// the order in which the transfers commit. The ordinary move checks
// still require independent storage and reject outstanding loans.
func stageParallelSlices(fn *ir.Func, as *ir.AssignListStmt, owners *ir.NameSet) ir.Nodes {
	if as.Op() != ir.OAS2 || as.Def || len(as.Init()) != 0 || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
		return nil
	}
	local := func(n ir.Node) *ir.Name {
		x, ok := n.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || !sourceName(fn, x) || x.Addrtaken() || !fixedSlice(x.Type()) {
			return nil
		}
		return x
	}
	next := make(map[*ir.Name]*ir.Name)
	var sources ir.NameSet
	for i, lhs := range as.Lhs {
		dst, src := local(lhs), local(as.Rhs[i])
		if dst == nil || src == nil || !types.Identical(dst.Type(), src.Type()) || next[dst] != nil || sources.Has(src) {
			return nil
		}
		next[dst] = src
		sources.Add(src)
	}

	pos := as.Pos()
	var body ir.Nodes
	move := func(dst, src *ir.Name) {
		owners.Add(dst)
		owners.Add(src)
		body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, dst, src)))
	}
	// A path starts at the only destination whose previous value is
	// discarded. Consume each source before filling the slot it leaves.
	for _, lhs := range as.Lhs {
		dst := lhs.(*ir.Name)
		if sources.Has(dst) {
			continue
		}
		for next[dst] != nil {
			src := next[dst]
			delete(next, dst)
			move(dst, src)
			dst = src
		}
	}
	// Each remaining cycle needs one empty record. Visit in source
	// order for deterministic temporary names and cleanup order.
	for _, lhs := range as.Lhs {
		first := lhs.(*ir.Name)
		if next[first] == nil {
			continue
		}
		decl := ir.NewAssignStmt(pos, nil, nil)
		tmp := emptySliceSlot(fn, decl, first.Type())
		body.Append(typecheck.Stmt(decl))
		move(tmp, first)
		dst := first
		for next[dst] != first {
			src := next[dst]
			delete(next, dst)
			move(dst, src)
			dst = src
		}
		delete(next, dst)
		move(dst, tmp)
	}
	return ir.Nodes{ir.NewBlockStmt(pos, body)}
}
