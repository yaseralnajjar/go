// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"iter"
	"slices"
)

// A tuple declaration can define multiple independent owners.
type frameDefs map[*ir.Name]ir.Node

type frameSource struct {
	owner *ir.Name
	value ir.Node
}

// frameSources visits binding sites in acquisition order. A tuple shares
// one evaluation, but every slice result has its own storage and lifetime.
func frameSources(n ir.Node) iter.Seq2[int, frameSource] {
	return func(yield func(int, frameSource) bool) {
		switch as := n.(type) {
		case *ir.AssignStmt:
			if p, ok := as.X.(*ir.Name); ok {
				yield(0, frameSource{p, as.Y})
			}
		case *ir.AssignListStmt:
			if call := ownedSliceTuple(as); call != nil {
				for i, f := range call.Fun.Type().Results() {
					if f.Type.IsSlice() && !yield(i, frameSource{as.Lhs[i].(*ir.Name), call}) {
						return
					}
				}
			}
		}
	}
}

func frameResult(n ir.Node, p *ir.Name) ir.OwnershipResult {
	for i, src := range frameSources(n) {
		if src.owner == p {
			call, _ := src.value.(*ir.CallExpr)
			return ir.OwnershipResult{Call: call, Index: i}
		}
	}
	return ir.OwnershipResult{}
}

// frameBindings collects declarations before rewriting any control flow.
// Only fresh results have independent storage. A returned formal borrows
// the caller's existing storage and is checked at the point of use.
func frameBindings(fn *ir.Func, stable, transferred ir.NameSet) frameDefs {
	var defs frameDefs
	hasSlice := false
	ir.VisitList(fn.Body, func(node ir.Node) {
		for _, src := range frameSources(node) {
			p, rhs := src.owner, src.value

			if p == nil || p.Defn != node && rhs != nil {
				continue
			}
			switch v := rhs.(type) {
			case nil:
				as, ok := node.(*ir.AssignStmt)
				if !ok || as.Def || !transferred.Has(p) || !zeroSliceLocal(p) {
					continue
				}
				hasSlice = true
			case *ir.MakeExpr:
				if !frameMake(v, transferred.Has(p)) {
					continue
				}
				hasSlice = true
			case *ir.UnaryExpr:
				if v.Op() == ir.ORECV && fixedSlice(v.Type()) {
					hasSlice = true
					break
				}
				// Only a defining new marked for stable storage
				// becomes a call to ownershipAlloc in bind.
				if !stable.Has(p) || !localNew(p) {
					continue
				}
			case *ir.CallExpr:
				if v.Op() != ir.OCALLFUNC || v.Type() == nil {
					continue
				}
				if p.Type().IsSlice() {
					if _, ok := fixedCallee(v); !ok && !cloneCallee(v) && !ownedSliceCall(v) {
						continue
					}
					hasSlice = true
				} else if !p.Type().IsPtr() || relaySource(v) != nil || fieldGetter(v) != nil || elementLookup(directTarget(v)) {
					continue
				}
			default:
				continue
			}
			if defs == nil {
				defs = make(frameDefs)
			}
			defs[p] = node
		}
	})
	if !hasSlice || !fixedHost(fn) {
		return nil
	}
	return defs
}

// Verify the allocator signature as well as the byte count. A
// different instantiation can have the same machine representation.
func directAllocation(call *ir.CallExpr) bool {
	if !plainRuntimeCall(call, "ownershipAlloc", 1) || call.Type() == nil || !pointer(call.Type()) {
		return false
	}
	t := call.Type()
	sig, size := call.Fun.Type(), call.Args[0]
	return sig.NumParams() == 1 && sig.NumResults() == 1 && sig.Param(0).Type.IsUintptr() &&
		types.Identical(sig.Result(0).Type, t) && len(size.Init()) == 0 && size.Type().IsUintptr() &&
		validOwnedBytes(t.Elem().Size()) && bound(size, -1) == t.Elem().Size()
}

// A frame acquires a pointer either from a checked factory or
// from the exact typed allocation emitted for a stable address.
func framePointer(call *ir.CallExpr, provisional bool) bool {
	return directAllocation(call) || pointerFactory(call, provisional)
}

func pointerFactory(call *ir.CallExpr, checkingSource bool) bool {
	return freshPointerCall(call, checkingSource) && scalarArguments(call, call.Fun.Type())
}

// Local fresh pointer summaries are published after all source bodies have
// been checked. The final audit requires the published fact for both local
// and imported calls.
func freshPointerCall(call *ir.CallExpr, checkingSource bool) bool {
	f, ok := call.Fun.(*ir.Name)
	if call.Op() != ir.OCALLFUNC || !ok || f.Class != ir.PFUNC || f.Func == nil || len(call.Init()) != 0 {
		return false
	}
	fn, sig := f.Func, f.Type()
	if fn.Inl != nil || fn.Wrapper() || fn.OClosure != nil || sig.Recv() != nil ||
		!freshPointerType(sig) || !types.Identical(call.Type(), sig.Result(0).Type) {
		return false
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	if sig.HasShape() || fn.Dupok() {
		// The regular argument check verifies the dictionary and binds
		// its exact slot. Require a local body and a final fresh result.
		if !scalarFactory(fn) || call.Fun != fn.Nname || len(call.Args) != sig.NumParams() || call.GoDefer || call.IsDDD || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 {
			return false
		}
		return fact.Result == freshResult || checkingSource && fact.Result == 0
	}
	if checkingSource && concreteBody(fn) {
		return fact.Result == 0 || fact.Result == freshResult
	}
	return fact.Result == freshResult
}

func scalarArguments(call *ir.CallExpr, sig *types.Type) bool {
	if len(call.Args) != sig.NumParams() {
		return false
	}
	for i, f := range sig.Params() {
		if !scalar(f.Type) || !types.Identical(f.Type, call.Args[i].Type()) {
			return false
		}
	}
	return true
}

func frameCall(pkg *ir.Package, p *ir.Name, call *ir.CallExpr, result int) ir.OwnershipFrameCall {
	fn := directTarget(call)
	fact := pkg.OwnershipSummaries[fn]
	if size, fixed := constantMake(pkg.OwnershipSliceMakes[call]); fixed {
		fact.SliceLen = uint64(size.length)
		fact.SliceCap = uint64(size.capacity)
	}
	return ir.OwnershipFrameCall{
		LengthSource: resultLengthSource(pkg, call, result),
		Owner:        p, Callee: fn, SliceLen: fact.SliceLen, SliceCap: fact.SliceCap, SliceField: fact.SliceField,
	}
}

// An initially nil slice can become an owner by appending to it.
// Such a frame needs the complete audit even without an allocating call.
func recordFrame(fn *ir.Func) map[ir.OwnershipResult]ir.OwnershipFrameCall {
	pkg := typecheck.Target
	if pkg.OwnershipFrameCalls == nil {
		pkg.OwnershipFrameCalls = make(map[*ir.Func]map[ir.OwnershipResult]ir.OwnershipFrameCall)
	}
	calls := pkg.OwnershipFrameCalls[fn]
	if calls == nil {
		calls = make(map[ir.OwnershipResult]ir.OwnershipFrameCall)
		pkg.OwnershipFrameCalls[fn] = calls
	}
	return calls
}

func recordFrameCall(fn *ir.Func, p *ir.Name, call *ir.CallExpr, guard *ir.IfStmt) {
	calls := recordFrame(fn)
	fact := frameCall(typecheck.Target, p, call, 0)
	fact.SizeGuard = guard
	calls[ir.OwnershipResult{Call: call}] = fact
	call.NoInline = true
}

// A frame pointer can supply a map identity, never a pointer value.
// Before checking the body, require the exact key operand of a local or
// borrowed table. After escape analysis, require the recorded lifetime
// proof for that same pair. Ordering verifies it a final time.
func frameMapKey(p *ir.Name, parent ir.Node, provisional bool) bool {
	if !pointer(p.Type()) {
		return false
	}
	var table ir.Node
	var store bool
	switch n := parent.(type) {
	case *ir.IndexExpr:
		if n.Op() != ir.OINDEXMAP || n.Index != p || len(n.Init()) != 0 {
			return false
		}
		table, store = n.X, n.Assigned
	case *ir.CallExpr:
		if n.Op() != ir.ODELETE || len(n.Args) != 2 || n.Args[1] != p {
			return false
		}
		table = n.Args[0]
	default:
		return false
	}
	m, ok := table.(*ir.Name)
	if !ok || m.Curfn != p.Curfn || m.Class != ir.PPARAM && m.Class != ir.PAUTO ||
		!identityMap(m.Type()) || !types.Identical(m.Type().Key(), p.Type()) {
		return false
	}
	if parent.Op() == ir.ODELETE && !removesKey(parent, m, p) {
		return false
	}
	if provisional {
		return localNew(p) || localIdentity(p.Curfn, p, true)
	}
	return verifiedLocalKey(p.Curfn, m, p, store)
}

// allowedFrameUse checks a use of the binding itself. The usual borrow
// checker separately validates the projections and the callee's effects.
func allowedFrameUse(p *ir.Name, parent, def ir.Node) bool {
	switch x := parent.(type) {
	case *ir.AssignListStmt:
		return x == def && slices.Contains(x.Lhs, ir.Node(p))
	case *ir.AssignStmt:
		return x.X == p && (x == def || p.Type().IsSlice() && (selfAppend(x, p) || selfPrefix(x, p)))
	case *ir.Decl:
		return x.X == p
	case *ir.CallExpr:
		if x.Op() == ir.OAPPEND {
			return len(x.Args) > 0 && x.Args[0] == p || spreadSource(x, p)
		}
		if borrowRuntimeCall(x) == "ownershipFree" {
			return p.Type().IsPtr() && len(x.Args) == 2 && x.Args[0] == p
		}
		return frameBorrowArg(x, p)
	case *ir.IndexExpr:
		return x.Op() == ir.OINDEX && x.X == p && (p.Type().IsSlice() || p.Type().Elem().IsArray())
	case *ir.StarExpr:
		return p.Type().IsPtr() && x.Op() == ir.ODEREF && x.X == p
	case *ir.SelectorExpr:
		return p.Type().IsPtr() && x.Op() == ir.ODOTPTR && x.X == p
	case *ir.SliceExpr:
		return x.X == p && view(x.Type()) && (p.Type().IsSlice() || p.Type().Elem().IsArray())
	case *ir.ConvExpr:
		// Walk requires either an independently owned snapshot or
		// a verified loan for one immediate call or comparison.
		if ir.StringSnapshotSource(x) {
			return x.X == p && len(x.Init()) == 0
		}
		return x.X == p && x.Op() == ir.OCONVNOP && view(p.Type()) && view(x.Type()) &&
			types.Identical(p.Type().Elem(), x.Type().Elem())
	case *ir.RangeStmt:
		return p.Type().IsSlice() && x.X == p
	case *ir.UnaryExpr:
		return p.Type().IsSlice() && (x.Op() == ir.OLEN || x.Op() == ir.OCAP || x.Op() == ir.OCLEAR || x.Op() == ir.OSPTR)
	case *ir.BinaryExpr:
		return p.Type().IsSlice() && frameViewUse(p, parent)
	}
	return false
}

// A relay chain keeps borrowing the original pointer as long as the
// result is immediately read or passed to another synchronous borrower.
func relayRoot(call *ir.CallExpr) *ir.Name {
	for {
		switch arg := relaySource(call).(type) {
		case *ir.Name:
			return arg
		case *ir.CallExpr:
			call = arg
		default:
			return nil
		}
	}
}

func borrowedRelayUse(n, parent ir.Node) bool {
	switch p := parent.(type) {
	case *ir.StarExpr:
		return p.Op() == ir.ODEREF && p.X == n
	case *ir.SelectorExpr:
		return p.Op() == ir.ODOTPTR && p.X == n
	case *ir.IndexExpr:
		return p.Op() == ir.OINDEX && p.X == n && n.Type().Elem().IsArray()
	case *ir.CallExpr:
		return frameBorrowArg(p, n)
	}
	return false
}

func frameBorrowArg(call *ir.CallExpr, arg ir.Node) bool {
	if call.Op() != ir.OCALLFUNC {
		return false
	}
	if sel, ok := call.Fun.(*ir.SelectorExpr); ok && sel.Op() == ir.OMETHEXPR {
		if !directErrorCall(call) || !frameErrorResults(errorTarget(call)) {
			return false
		}
	} else if f, ok := call.Fun.(*ir.Name); !ok || f.Class != ir.PFUNC || f.Sym().Pkg == ir.Pkgs.Runtime {
		return false
	}
	for i, a := range call.Args {
		if a == arg && i < call.Fun.Type().NumParams() && types.Identical(arg.Type(), call.Fun.Type().Param(i).Type) {
			return true
		}
	}
	return false
}

// movedPointer identifies only a declaration that preserves the exact
// pointer type. A relay of a local or borrowed pointer has no drop to move.
func movedPointer(as *ir.AssignStmt) *ir.Name {
	dst, ok := as.X.(*ir.Name)
	if !ok || dst.Defn != as || dst.Type() == nil || !dst.Type().IsPtr() {
		return nil
	}
	v := as.Y
	if arg := relaySource(v); arg != nil {
		v = arg
	}
	src, ok := v.(*ir.Name)
	if !ok || src == dst || !types.Identical(src.Type(), dst.Type()) {
		return nil
	}
	return src
}

// A view borrows from its original base. It can be projected again or
// consumed immediately, but cannot replace an owner or escape the call.
func frameViewRoot(n ir.Node) *ir.Name {
	switch n.(type) {
	case *ir.SliceExpr, *ir.ConvExpr:
	default:
		return nil
	}
	for {
		switch x := n.(type) {
		case *ir.SliceExpr:
			n = x.X
		case *ir.ConvExpr:
			if x.Op() != ir.OCONVNOP || !view(x.Type()) {
				return nil
			}
			n = x.X
		case *ir.Name:
			return x
		default:
			return nil
		}
	}
}

func frameViewUse(n, parent ir.Node) bool {
	switch x := parent.(type) {
	case *ir.AssignStmt:
		p, ok := x.X.(*ir.Name)
		return ok && x.Y == n && selfPrefix(x, p)
	case *ir.ReturnStmt:
		return returnedView(n)
	case *ir.SliceExpr:
		return x.X == n
	case *ir.ConvExpr:
		if x.Op() == ir.ORUNES2STR {
			return x.X == n && len(x.Init()) == 0 && ir.StringSnapshotSource(x)
		}
		if x.Op() == ir.OBYTES2STR {
			// Check the projection here. The call checker and walk
			// verify non-retention and the single use of this header.
			_, ok := byteViewSource(x)
			return ok && x.X == n && len(x.Init()) == 0
		}
		return x.Op() == ir.OCONVNOP && view(x.Type()) && types.Identical(n.Type().Elem(), x.Type().Elem())
	case *ir.CallExpr:
		return spreadSource(x, n) || frameBorrowArg(x, n)
	case *ir.UnaryExpr:
		return x.Op() == ir.OLEN || x.Op() == ir.OCAP || x.Op() == ir.OCLEAR
	case *ir.RangeStmt:
		return x.X == n
	case *ir.IndexExpr:
		return x.X == n && x.Op() == ir.OINDEX
	case *ir.BinaryExpr:
		return x.Op() == ir.OCOPY || (x.Op() == ir.OEQ || x.Op() == ir.ONE) && (ir.IsNil(x.X) || ir.IsNil(x.Y))
	}
	return false
}

// Some windows are assigned to a selector on different incoming
// edges. Collect them until all owners are known and the borrow
// analysis can check the complete set of reaching assignments.
func checkFrameUses(fn *ir.Func, defs frameDefs, inputs map[*ir.StructKeyExpr]*ir.Name) []*ir.AssignStmt {
	var pending []*ir.AssignStmt
	bindSnapshotWindows(fn, defs)
	var visit func(ir.Node, ir.Node)
	visit = func(n, parent ir.Node) {
		if as, ok := n.(*ir.AssignListStmt); ok && pointerRotation(as) {
			return
		}
		if as, ok := n.(*ir.AssignStmt); ok {
			if p, ok := as.X.(*ir.Name); ok && p.Defn == as && p.Type().IsPtr() &&
				(defs[movedPointer(as)] != nil || as.Y != nil && as.Y.Op() == ir.ORECV) {
				defs[p] = as
			}
		}
		if call, ok := n.(*ir.CallExpr); ok && call.Type() != nil && call.Type().IsPtr() && defs[relayRoot(call)] != nil && !borrowedRelayUse(call, parent) {
			if as, ok := parent.(*ir.AssignStmt); !ok || movedPointer(as) != relayRoot(call) {
				reject(call, "cannot transfer or reassign an owner in a fixed allocation frame")
			}
		}
		if defs[frameViewRoot(n)] != nil && !frameViewUse(n, parent) {
			var root *ir.Name
			if as, ok := parent.(*ir.AssignStmt); ok && as.Y == n {
				_, root = frameViewBinding(as)
				if root == nil && !as.Def && copySource(n) != nil {
					pending = append(pending, as)
					root = copySource(n)
				}
			}
			if root == nil {
				reject(n, "a view of an owned allocation must be borrowed immediately")
			}
		}
		if p, ok := n.(*ir.Name); ok && defs[p] != nil && !allowedFrameUse(p, parent, defs[p]) && !frameMapKey(p, parent, true) {
			if ret, ok := parent.(*ir.ReturnStmt); ok && returnsOwnedSlice(fn) && slices.Contains(ret.Results, ir.Node(p)) {
				return // transferSlice checks its live storage record
			}
			if k, ok := parent.(*ir.StructKeyExpr); ok && inputs[k] == p && k.Value == p {
				return
			}
			// bind diagnoses moves and reassignments at their source.
			if parent.Op() != ir.OAS && parent.Op() != ir.OSEND {
				reject(parent, "unsupported use of a fixed allocation owner")
			}
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool { visit(child, n); return false })
	}
	visit(fn, nil)
	return pending
}
