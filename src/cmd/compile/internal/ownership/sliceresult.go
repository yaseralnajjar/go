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

// Unlike a view, a fresh slice has no source parameter. Unlike a
// clone, it promises no relationship between input and output lengths.
func ownedSliceSignature(fn *ir.Func) bool {
	return validOwnedSliceSignature(fn, typecheck.Target.OwnershipSummaries[fn].ErrorResult, true)
}

// The only non-scalar suffix is a checked error. It arrives in export
// data as an interface and becomes two static strings before checking.
func validOwnedSliceSignature(fn *ir.Func, withError, lowered bool) bool {
	sig := fn.Type()
	if fn.Wrapper() || fn.OClosure != nil || fn.Sym().Linkname != "" || sig.HasShape() || sig.IsVariadic() || sig.Recv() != nil ||
		sig.NumResults() == 0 || sig.Result(0).Sym != nil || !fixedSlice(sig.Result(0).Type) {
		return false
	}
	tail := sig.Results()[1:]
	if withError {
		n := len(tail)
		if lowered {
			if n < 2 || tail[n-2].Type != types.Types[types.TSTRING] || tail[n-1].Type != types.Types[types.TSTRING] {
				return false
			}
			tail = tail[:n-2]
		} else {
			if n == 0 || tail[n-1].Type != types.ErrorType {
				return false
			}
			tail = tail[:n-1]
		}
	}
	for _, f := range tail {
		if f.Sym != nil || !scalar(f.Type) {
			return false
		}
	}
	for _, f := range sig.Params() {
		if !copyValue(f.Type) && !view(f.Type) && !pointer(f.Type) && !borrowedRecord(f.Type) {
			return false
		}
	}
	return true
}

func returnsOwnedSlice(fn *ir.Func) bool {
	return fn != nil && typecheck.Target.OwnershipSummaries[fn].Result == ownedSliceResult
}

func ownedSliceCall(call *ir.CallExpr) bool {
	fn := directTarget(call)
	if !returnsOwnedSlice(fn) || !ownedSliceSignature(fn) || call.GoDefer || call.IsDDD || len(call.Init()) != 0 ||
		len(call.Args) != fn.Type().NumParams() || call.Type() == nil {
		return false
	}
	sig := fn.Type()
	if sig.NumResults() > 1 {
		return call.Type() == sig.ResultsTuple()
	}
	return types.Identical(call.Type(), sig.Result(0).Type)
}

// Only a fresh local can receive the leading owner. The existing
// tuple verifier checks the single evaluation and all result slots.
func ownedSliceTuple(as *ir.AssignListStmt) *ir.CallExpr {
	if as == nil || as.Op() != ir.OAS2 || !as.Def || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
		return nil
	}
	p, ok := as.Lhs[0].(*ir.Name)
	if !ok || ir.IsBlank(p) || p.Defn != as || p.Class != ir.PAUTO || p.IsClosureVar() || p.Addrtaken() || !view(p.Type()) {
		return nil
	}
	inner := resultCallInit(as.Rhs[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
		return nil
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || !ownedSliceCall(call) || call.Fun.Type().NumResults() != len(as.Lhs) || !types.Identical(call.Fun.Type().Result(0).Type, p.Type()) {
		return nil
	}
	return call
}

func (c *checker) adoptSliceTuple(as, inner *ir.AssignListStmt, call *ir.CallExpr, direct bool) {
	p := as.Lhs[0].(*ir.Name)
	if !direct || c.frame[p] != as || c.live[p] != 0 || !verifiedResultTemps(c.fn, call.Fun.Type(), inner, as.Rhs) {
		reject(as, "owned slice tuple requires a new local and a direct call")
		return
	}
	if !c.checkResultTemps(inner, as.Rhs, inner.Lhs[0], call) {
		return
	}
	for i, dst := range as.Lhs[1:] {
		if ir.IsBlank(dst) {
			continue
		}
		x, ok := dst.(*ir.Name)
		if !ok || !types.Identical(x.Type(), inner.Lhs[i+1].Type()) || !copyValue(x.Type()) {
			reject(dst, "invalid scalar destination beside an owned result")
			return
		}
		c.write(x)
	}
	c.seedSlice(as, p, call)
	recordFrameCall(c.fn, p, call, nil)
	c.declare(p)
	c.trackSlice(p, 0)
	c.setExtent(p, extent{})
}

// Visit callees first so a direct return can rely on their result
// contracts without depending on declaration order. The final audit
// still requires an allocation proof at every actual acquisition.
func recordSliceResults(pkg *ir.Package, checked []*ir.Func, handlers recoverySites) {
	ir.VisitFuncsBottomUp(checked, func(group []*ir.Func, recursive bool) {
		for _, fn := range group {
			fact := pkg.OwnershipSummaries[fn]
			if fact.Result != 0 || requiresContract(fact) || !concreteBody(fn) || !ownedSliceSignature(fn) {
				continue
			}
			if !recursive {
				ir.WithFunc(fn, func() { bindReturnedSlices(fn) })
			}
			if ownedSliceCandidate(fn, handlers) {
				fact.Result = ownedSliceResult
				saveSummary(pkg, fn, fact)
				fn.Pragma |= ir.Noinline
			}
		}
	})
}

// Give a fresh return expression a local slot at the point where it
// was evaluated. Preserve the original tuple assignment so neither the
// call nor its arguments can be evaluated twice.
func bindReturnedSlices(fn *ir.Func) {
	temps := temporaryOwners{fn: fn}
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok || len(ret.Init()) != 0 || len(ret.Results) != fn.Type().NumResults() {
			return nil
		}
		v := ret.Results[0]
		if call, _ := returnedCall(fn, ret); call != nil && ownedSliceCall(call) {
			as := ir.NewAssignListStmt(ret.Pos(), ir.OAS2, nil, ret.Results)
			as.Def = true
			for _, result := range fn.Type().Results() {
				as.Lhs.Append(declareOwnerSlot(fn, as, result.Type))
			}
			ret.Results = slices.Clone(as.Lhs)
			return ir.Nodes{typecheck.Stmt(as), ret}
		}
		if !types.Identical(v.Type(), fn.Type().Result(0).Type) {
			return nil
		}
		switch x := v.(type) {
		case *ir.SliceExpr:
			if sliceProjection(x) == nil {
				return nil
			}
		case *ir.MakeExpr:
			if !frameMake(x, true) {
				return nil
			}
		case *ir.CallExpr:
			if temporaryOwner(x) == nil || returnsList(directTarget(x)) {
				return nil
			}
		default:
			return nil
		}
		as := temps.bind(v)
		ret.Results[0] = as.X
		return ir.Nodes{as, ret}
	})
}

// The frame analysis checks the acquisitions, growth and
// exits. Only nominate direct returns of local declarations here.
// Require a distinct allocation proof at every return, including
// returns inside loops and branches.
func ownedSliceCandidate(fn *ir.Func, handlers recoverySites) bool {
	found := false
	bad := ir.Any(fn, func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.GoDeferStmt:
			return n.Op() != ir.ODEFER
		case *ir.ClosureExpr:
			return !handlers.source[n]
		case *ir.ReturnStmt:
			if len(n.Results) != fn.Type().NumResults() {
				return true
			}
			if nilSlice(n.Results[0]) {
				return false // no owner crosses this edge
			}
			p := sliceTransferOwner(n.Results[0])
			if p == nil || p.Curfn != fn || p.Class != ir.PAUTO || p.Addrtaken() || p.IsClosureVar() {
				return true
			}
			if zeroSliceLocal(p) {
				found = true
				return false
			}
			if as, ok := p.Defn.(*ir.AssignListStmt); ok {
				found = true
				return !as.Def || len(as.Lhs) == 0 || as.Lhs[0] != p
			}
			as, ok := p.Defn.(*ir.AssignStmt)
			if !ok || as.X != p || !as.Def || as.Y == nil {
				return true
			}
			found = true
			return as.Y.Op() != ir.OMAKESLICE && as.Y.Op() != ir.OCALLFUNC
		}
		return false
	})
	return found && !bad
}

// An escaping result can change the stack growth strategy in ordinary
// Go. Keep capacity unobservable on both sides of the call, including
// through copies and projected views.
func sliceResultCaps(fn *ir.Func, private map[*ir.Name]bool, transferred *ir.NameSet, parallel ir.NameSet) bool {
	// Include both ends even when an outer owner moves into a nested
	// scope. Classify the entire assignment before inferring loans.
	for p := range parallel {
		private[p] = true
		transferred.Add(p)
	}
	found, stores := len(parallel) != 0, false
	ir.VisitList(fn.Body, func(n ir.Node) {
		var p *ir.Name
		switch v := n.(type) {
		case *ir.ReturnStmt:
			if returnsOwnedSlice(fn) && len(v.Results) > 0 {
				p = sliceTransferOwner(v.Results[0])
				if p != nil {
					transferred.Add(p)
				}
			}
		case *ir.SendStmt:
			if fixedSlice(v.Value.Type()) {
				p = sliceTransferOwner(v.Value)
				if p != nil {
					transferred.Add(p)
				}
			}
		case *ir.AssignStmt, *ir.AssignListStmt:
			if as, ok := n.(*ir.AssignStmt); ok && sliceStoreSource(as) != nil {
				stores = true
			}
			dst, rhs := frameBinding(v)
			if rhs != nil && rhs.Op() == ir.ORECV && fixedSlice(rhs.Type()) {
				p = dst
			}
			if call, ok := rhs.(*ir.CallExpr); ok && ownedSliceCall(call) {
				p = dst
			}
		}
		if p != nil {
			private[p] = true
			found = true
		}
	})
	if stores && planSliceStores(fn, private, transferred) {
		return true
	}
	return found
}

func (c *checker) transferSlice(ret *ir.ReturnStmt) ir.Node {
	if len(ret.Results) != c.fn.Type().NumResults() || len(ret.Init()) != 0 {
		reject(ret, "slice transfer requires a direct return")
		return ret
	}
	p := sliceTransferOwner(ret.Results[0])
	record := c.growing[p]
	if !nilSlice(ret.Results[0]) && (p == nil || !c.sliceHeader(ret.Results[0], p) || !c.resultSlices.Has(p) || c.frame[p] == nil || c.live[p] <= 0 ||
		record == nil || !slices.Contains(c.heap, p) || c.retainedSlices[p] || c.pinned[p] && ir.Reassigned(p)) {
		reject(ret, "cannot return a slice borrow or an unverified backing array")
		return ret
	}
	pos := ret.Pos()
	// Evaluate the other results before releasing any inputs or
	// repacking the array. The returned header itself is a local
	// variable, read after evaluating all call operands as in Go.
	var body ir.Nodes
	for i, v := range ret.Results[1:] {
		c.copyOperand(v)
		tmp := typecheck.TempAt(pos, c.fn, c.fn.Type().Result(i+1).Type)
		body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, tmp, v)))
		ret.Results[i+1] = tmp
	}
	exit := frameExit(nil)
	if p != nil {
		elem := p.Type().Elem()
		fn := typecheck.LookupRuntime("ownershipReturnSlice", elem, record.Type(), elem)
		ret.Results[0] = typecheck.Call(pos, fn, ir.Nodes{ret.Results[0], typecheck.NodAddr(record), ir.NewUintptr(pos, elem.Size())}, false)
		exit = frameExit(p)
	}
	// Every operand has been evaluated. The owner is still live while
	// deferred calls run, including when a later defer recovers.
	body = append(body, c.deferredCalls()...)
	body = append(body, c.cleanup(pos, exit)...)
	if len(body) == 0 {
		return ret
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(body, ret)))
}

func sliceTransfer(ret *ir.ReturnStmt) (*ir.Name, *ir.CallExpr) {
	if len(ret.Results) == 0 {
		return nil, nil
	}
	call, ok := ret.Results[0].(*ir.CallExpr)
	if !ok || !plainRuntimeCall(call, "ownershipReturnSlice", 3) {
		return nil, nil
	}
	return sliceTransferOwner(call.Args[0]), call
}

// Reconstruct the transfer from the final IR. The result must use
// precisely the storage record seeded by the allocation and updated at
// every growth. flow independently checks liveness and the drop suffix.
func (a *fixedAudit) returnedSlice(ret *ir.ReturnStmt) (*ir.Name, bool) {
	if !returnsOwnedSlice(a.viewCaller) || len(ret.Init()) != 0 || len(ret.Results) != a.viewCaller.Type().NumResults() {
		return nil, false
	}
	empty := nilSlice(ret.Results[0])
	for i, v := range ret.Results[1:] {
		// Recovering before a return produces the zero tuple. Only
		// literal zeros can bypass the ordinary result temporaries.
		if empty && v.Op() == ir.OLITERAL && len(v.Init()) == 0 &&
			types.Identical(v.Type(), a.viewCaller.Type().Result(i+1).Type) && ir.IsZero(v) {
			continue
		}
		tmp, ok := v.(*ir.Name)
		if !ok || !tmp.AutoTemp() || tmp.Curfn != a.viewCaller || tmp.Class != ir.PAUTO || tmp.Addrtaken() ||
			!types.Identical(tmp.Type(), a.viewCaller.Type().Result(i+1).Type) {
			return nil, false
		}
	}
	if empty {
		return nil, types.Identical(ret.Results[0].Type(), a.viewCaller.Type().Result(0).Type)
	}
	p, call := sliceTransfer(ret)
	if p == nil || a.sliceHeader(call.Args[0]) != p || a.stackGrowth.Has(p) || a.owners[p].def == nil || a.storage[p] == nil || !types.Identical(p.Type(), call.Type()) ||
		!types.Identical(p.Type(), a.viewCaller.Type().Result(0).Type) {
		return nil, false
	}
	addr, ok := call.Args[1].(*ir.AddrExpr)
	width := call.Args[2]
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.X != a.storage[p] ||
		!width.Type().IsUintptr() || len(width.Init()) != 0 || bound(width, -1) != p.Type().Elem().Size() {
		return nil, false
	}
	return p, true
}
