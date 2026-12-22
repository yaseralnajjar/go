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

func sliceInstance(fn *ir.Func) bool {
	if !instantiatedBody(fn) || fn.Pragma&^(ir.Noinline|ir.Nosplit) != 0 {
		return false
	}
	// After call verification a fallible shape has a unique local
	// entry. The frame audit must still see its instantiated body.
	return fn.Dupok() || fn.Sym().Pkg == types.LocalPkg &&
		typecheck.Target.OwnershipSummaries[fn].Unwinds && failureBit(fn.Type())
}

// Unlike a view, a fresh slice has no source parameter. Unlike a
// clone, it promises no relationship between input and output lengths.
func ownedSliceSignature(fn *ir.Func) bool {
	return validOwnedSliceSignature(fn, typecheck.Target.OwnershipSummaries[fn], true)
}

// Each slice result transfers independent storage. A trailing checked
// error arrives in export data as an interface and becomes two static
// strings before checking.
func validOwnedSliceSignature(fn *ir.Func, fact ir.OwnershipSummary, lowered bool) bool {
	sig := fn.Type()
	if fn.Wrapper() || fn.OClosure != nil || fn.Sym().Linkname != "" || sig.HasShape() && !sliceInstance(fn) || sig.IsVariadic() || sig.Recv() != nil ||
		sig.NumResults() == 0 {
		return false
	}
	results := sig.Results()
	// Failure travels outside the source tuple, after any checked
	// error. Both suffixes are independent of backing storage.
	if lowered && fact.Unwinds && failureBit(sig) {
		results = results[:len(results)-1]
	}
	if fact.ErrorResult {
		results = errorPrefix(results, lowered)
	}
	if !ownedSliceResults(results) {
		return false
	}
	for _, f := range sig.Params()[firstDataParam(fn):] {
		if !copyResult(f.Type) && !view(f.Type) && !pointer(f.Type) && !borrowedRecord(f.Type) {
			return false
		}
	}
	return true
}

func ownedSliceResults(results []*types.Field) bool {
	found := false
	for _, f := range results {
		if f.Sym != nil || !plainResult(f.Type) && !fixedSlice(f.Type) {
			return false
		}
		found = found || f.Type.IsSlice()
	}
	return found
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

// Each owner requires a fresh local. The existing
// tuple verifier checks the single evaluation and all result slots.
func ownedSliceTuple(as *ir.AssignListStmt) *ir.CallExpr {
	if as == nil || as.Op() != ir.OAS2 || !as.Def || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
		return nil
	}
	inner := sliceCallInit(as.Rhs[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
		return nil
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || !ownedSliceCall(call) || call.Fun.Type().NumResults() != len(as.Lhs) {
		return nil
	}
	for i, f := range call.Fun.Type().Results() {
		if !f.Type.IsSlice() {
			continue
		}
		p, ok := as.Lhs[i].(*ir.Name)
		if !ok || ir.IsBlank(p) || p.Defn != as || p.Class != ir.PAUTO || p.IsClosureVar() || p.Addrtaken() || !types.Identical(p.Type(), f.Type) {
			return nil
		}
	}
	return call
}

func (c *checker) adoptSliceTuple(as, inner *ir.AssignListStmt, call *ir.CallExpr, direct bool) {
	if !direct || !verifiedResultTemps(c.fn, call.Fun.Type(), inner, as.Rhs) {
		reject(as, "owned slice tuple requires new locals and a direct call")
		return
	}
	if !c.checkResultTemps(inner, as.Rhs, inner.Lhs[0], call) {
		return
	}
	if c.signals.value(directTarget(call)) {
		c.guardSliceResults(as, inner)
	}
	calls := recordFrame(c.fn)
	call.NoInline = true
	for i, dst := range as.Lhs {
		if ir.IsBlank(dst) {
			continue
		}
		p, ok := dst.(*ir.Name)
		if !ok || !types.Identical(p.Type(), inner.Lhs[i].Type()) {
			reject(dst, "invalid destination beside an owned result")
			return
		}
		if !p.Type().IsSlice() {
			if !copyResult(p.Type()) {
				reject(dst, "invalid copy destination beside an owned result")
				return
			}
			c.write(p)
			continue
		}
		if c.frame[p] != as || c.live[p] != 0 {
			reject(dst, "owned slice result requires a distinct new local")
			return
		}
		fact := frameCall(typecheck.Target, p, call, i)
		fact.Storage = c.sliceRecord(p)
		as.PtrInit().Append(typecheck.Stmt(ir.NewAssignStmt(as.Pos(), fact.Storage, nil)))
		calls[ir.OwnershipResult{Call: call, Index: i}] = fact
		c.declare(p)
		c.trackSlice(p, 0)
		c.resultExtent(p, fact.LengthSource)
	}
}

// Visit callees first so a direct return can rely on their result
// contracts without depending on declaration order. The final audit
// still requires an allocation proof at every actual acquisition.
func recordSliceResults(pkg *ir.Package, checked []*ir.Func, handlers recoverySites) {
	ir.VisitFuncsBottomUp(checked, func(group []*ir.Func, recursive bool) {
		for _, fn := range group {
			fact := pkg.OwnershipSummaries[fn]
			if fact.Result != 0 || requiresContract(fact) || !concreteBody(fn) && !sliceInstance(fn) || !ownedSliceSignature(fn) {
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
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok || len(ret.Init()) != 0 || len(ret.Results) != fn.Type().NumResults() {
			return nil
		}
		if call, _ := returnedCall(fn, ret); call != nil && ownedSliceCall(call) {
			as := ir.NewAssignListStmt(ret.Pos(), ir.OAS2, nil, ret.Results)
			as.Def = true
			for _, result := range fn.Type().Results() {
				as.Lhs.Append(declareOwnerSlot(fn, as, result.Type))
			}
			ret.Results = slices.Clone(as.Lhs)
			return ir.Nodes{typecheck.Stmt(as), ret}
		}
		// Stage acquisitions in result order. An intervening expression
		// may call user code or fail, and must run before the next allocation.
		// Named headers need no copy and remain subject to the move proof.
		var slots []*ir.Node
		start := 0
		for i, v := range ret.Results {
			if !v.Type().IsSlice() || v.Op() == ir.ONAME || nilSlice(v) {
				continue
			}
			if len(v.Init()) != 0 || !types.Identical(v.Type(), fn.Type().Result(i).Type) {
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
			for j := start; j < i; j++ {
				if !ret.Results[j].Type().IsSlice() {
					slots = append(slots, &ret.Results[j])
				}
			}
			slots = append(slots, &ret.Results[i])
			start = i + 1
		}
		if len(slots) == 0 {
			return nil
		}
		return append(stageSlots(fn, slots, nil), ret)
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
			for i, v := range n.Results {
				if !fn.Type().Result(i).Type.IsSlice() || nilSlice(v) {
					continue
				}
				p := sliceTransferOwner(v)
				if p == nil || p.Curfn != fn || p.Class != ir.PAUTO || p.Addrtaken() || p.IsClosureVar() {
					return true
				}
				found = true
				if zeroSliceLocal(p) {
					continue
				}
				switch as := p.Defn.(type) {
				case *ir.AssignListStmt:
					if !as.Def || !slices.Contains(as.Lhs, ir.Node(p)) {
						return true
					}
				case *ir.AssignStmt:
					if as.X != p || !as.Def || as.Y == nil || as.Y.Op() != ir.OMAKESLICE && as.Y.Op() != ir.OCALLFUNC {
						return true
					}
				default:
					return true
				}
			}
		}
		return false
	})
	return found && !bad
}

// An escaping result can change the stack growth strategy in ordinary
// Go. Keep capacity unobservable on both sides of the call, including
// through copies and projected views.
func sliceResultCaps(fn *ir.Func, private map[*ir.Name]bool, transferred *ir.NameSet, parallel ir.NameSet, messages *messageCaps) bool {
	// Include both ends even when an outer owner moves into a nested
	// scope. Classify the entire assignment before inferring loans.
	for p := range parallel {
		private[p] = true
		transferred.Add(p)
	}
	found, stores := len(parallel) != 0, false
	writes := indexOracle(fn)
	transfer := func(p *ir.Name) {
		if p != nil {
			transferred.Add(p)
			private[p] = true
			found = true
		}
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.ReturnStmt:
			if returnsOwnedSlice(fn) {
				for _, result := range v.Results {
					if result.Type().IsSlice() {
						transfer(sliceTransferOwner(result))
					}
				}
			}
		case *ir.SendStmt:
			if fixedSlice(v.Value.Type()) {
				transfer(sliceTransferOwner(v.Value))
			}
		case *ir.AssignStmt, *ir.AssignListStmt:
			if as, ok := n.(*ir.AssignStmt); ok && sliceStoreSource(as) != nil {
				stores = true
			}
			for i, src := range frameSources(v) {
				rhs := src.value
				call, _ := rhs.(*ir.CallExpr)
				if rhs != nil && rhs.Op() == ir.ORECV && fixedSlice(rhs.Type()) || call != nil && ownedSliceCall(call) {
					// A reassignment can introduce a new growth policy even when
					// the initial result has an explicit capacity.
					if src.owner.Defn != n || writes().Reassigned(src.owner) || !explicitResultCap(call, i) && !messages.exact(rhs) {
						private[src.owner] = true
					}
					found = true
				}
			}
		}
	})
	if stores && planSliceStores(fn, private, transferred) {
		return true
	}
	return found
}

func (c *checker) transferSlice(ret *ir.ReturnStmt) ir.Node {
	sig := c.fn.Type()
	count := sig.NumResults()
	if c.signals.value(c.fn) {
		count--
	}
	if len(ret.Results) != count {
		reject(ret, "slice transfer requires a direct return")
		return ret
	}
	pos := ret.Pos()
	exit := frameExit(nil)
	// Fault guards on result expressions must run before any
	// backing storage is removed from the frame.
	body := ir.TakeInit(ret)
	// Evaluate all ordinary results while inputs are live. The slice
	// operands are stable local headers or nil. Only pack them after
	// evaluating the other operands and running deferred calls.
	for i, v := range ret.Results {
		t := sig.Result(i).Type
		if !t.IsSlice() {
			c.copyOperand(v)
			tmp := typecheck.TempAt(pos, c.fn, t)
			body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, tmp, v)))
			ret.Results[i] = tmp
			continue
		}
		if nilSlice(v) {
			continue
		}
		p := sliceTransferOwner(v)
		record := c.growing[p]
		if p == nil || !c.sliceHeader(v, p) || !c.resultSlices.Has(p) || c.frame[p] == nil || c.live[p] <= 0 ||
			record == nil || !slices.Contains(c.heap, p) || c.retainedSlices[p] || c.pinned[p] && ir.Reassigned(p) {
			reject(v, "cannot return a slice borrow or an unverified backing array")
			return ret
		}
		if exit.moved.Has(p) {
			reject(v, "cannot transfer the same backing array to multiple results")
			return ret
		}
		exit.moved.Add(p)
		elem := p.Type().Elem()
		fn := typecheck.LookupRuntime("ownershipReturnSlice", elem, record.Type(), elem)
		ret.Results[i] = typecheck.Call(pos, fn, ir.Nodes{v, typecheck.NodAddr(record), ir.NewUintptr(pos, elem.Size())}, false)
	}
	if c.signals.value(c.fn) {
		ret.Results.Append(ir.NewZero(pos, types.Types[types.TBOOL]))
	}
	body = append(body, c.deferredCalls()...)
	body = append(body, c.cleanup(pos, exit)...)
	if len(body) == 0 {
		return ret
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(body, ret)))
}

func sliceTransfer(v ir.Node) (*ir.Name, *ir.CallExpr) {
	call, ok := v.(*ir.CallExpr)
	if !ok || !plainRuntimeCall(call, "ownershipReturnSlice", 3) {
		return nil, nil
	}
	return sliceTransferOwner(call.Args[0]), call
}

// Only accept the operand-free zero values emitted for recovery.
// Even a literal whose fields all evaluate to zero can have effects.
func zeroResultOperand(v ir.Node) bool {
	if len(v.Init()) != 0 {
		return false
	}
	if v.Op() == ir.OLITERAL {
		return ir.IsZero(v)
	}
	lit, ok := v.(*ir.CompLitExpr)
	return ok && (lit.Op() == ir.OSTRUCTLIT || lit.Op() == ir.OARRAYLIT) &&
		smallAggregate(lit.Type()) && len(lit.List) == 0 && lit.Prealloc == nil && lit.RType == nil
}

// Reconstruct every transfer from the final IR. A header must match
// the record seeded at acquisition and updated on each growth. No two
// results may consume the same record, even through distinct views.
func (a *fixedAudit) returnedSlices(ret *ir.ReturnStmt) (ir.NameSet, bool) {
	if !returnsOwnedSlice(a.viewCaller) || len(ret.Init()) != 0 || len(ret.Results) != a.viewCaller.Type().NumResults() {
		return nil, false
	}
	var moved, records ir.NameSet
	zero := false
	results := ret.Results
	failed := false
	if typecheck.Target.OwnershipSummaries[a.viewCaller].Unwinds {
		if !failureBit(a.viewCaller.Type()) {
			return nil, false
		}
		flag := results[len(results)-1]
		if flag.Op() != ir.OLITERAL || flag.Type() != types.Types[types.TBOOL] || len(flag.Init()) != 0 {
			return nil, false
		}
		failed = ir.BoolVal(flag)
		results = results[:len(results)-1]
	}
	for i, v := range results {
		t := a.viewCaller.Type().Result(i).Type
		if !types.Identical(v.Type(), t) || len(v.Init()) != 0 {
			return nil, false
		}
		if !t.IsSlice() {
			// Recovery before a return produces a zero tuple.
			if zeroResultOperand(v) {
				zero = true
				continue
			}
			tmp, ok := v.(*ir.Name)
			if failed || !ok || !tmp.AutoTemp() || tmp.Curfn != a.viewCaller || tmp.Class != ir.PAUTO || tmp.Addrtaken() {
				return nil, false
			}
			continue
		}
		if nilSlice(v) {
			continue
		}
		p, call := sliceTransfer(v)
		if p == nil || a.sliceHeader(call.Args[0]) != p || a.stackGrowth.Has(p) || a.owners[p].def == nil || a.storage[p] == nil ||
			moved.Has(p) || records.Has(a.storage[p]) || !types.Identical(p.Type(), t) {
			return nil, false
		}
		addr, ok := call.Args[1].(*ir.AddrExpr)
		width := call.Args[2]
		if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.X != a.storage[p] ||
			!width.Type().IsUintptr() || len(width.Init()) != 0 || bound(width, -1) != p.Type().Elem().Size() {
			return nil, false
		}
		moved.Add(p)
		records.Add(a.storage[p])
	}
	return moved, len(moved) == 0 || !failed && !zero
}
