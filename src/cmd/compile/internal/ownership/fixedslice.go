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

// A fixed result is an unnamed slice spanning the full capacity of exactly
// one allocation. There is no interior pointer, shortened capacity or realloc.
func fixedHeader(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.NumResults() != 1 ||
		sig.HasShape() || fn.Dupok() || fn.Wrapper() || fn.OClosure != nil || fn.Inl != nil {
		return false
	}
	for _, f := range sig.Params() {
		if !scalar(f.Type) {
			return false
		}
	}
	return sig.Result(0).Sym == nil
}

func fixedSlice(t *types.Type) bool {
	return t.IsSlice() && t.Sym() == nil && appendElement(t.Elem())
}

func fixedSignature(fn *ir.Func) bool {
	return fixedHeader(fn) && fixedSlice(fn.Type().Result(0).Type)
}

func validFixedSize(capacity, width uint64) bool {
	// The compiler must be able to represent [capacity]E. Its size limit
	// also bounds the multiplication made by the reader of an archive.
	// runtime.maxAlloc on the supported linux/amd64 target is 1<<48.
	return capacity > 0 && width > 0 && width <= maxSliceElementSize &&
		types.MaxWidth > 0 && capacity <= min(uint64(types.MaxWidth-1), maxOwnedBytes)/width
}

func validFixedSummary(fn *ir.Func, fact ir.OwnershipSummary) bool {
	return fixedSignature(fn) && fact.SliceLen <= fact.SliceCap && validFixedSize(fact.SliceCap, fact.ElemBytes) &&
		fact.ElemBytes == uint64(fn.Type().Result(0).Type.Elem().Size())
}

func fixedReturn(fn *ir.Func) *ir.ReturnStmt {
	if !fixedSignature(fn) || len(fn.Body) != 1 {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 || len(ret.Results[0].Init()) != 0 {
		return nil
	}
	return ret
}

// constantMake recognizes a fresh slice with no operand evaluation
// to order or repeat. An empty slice can still be a valid local even
// when it needs no allocation record.
func constantMake(m *ir.MakeExpr) (extent, bool) {
	if m == nil || m.Op() != ir.OMAKESLICE || len(m.Init()) != 0 || !view(m.Type()) ||
		m.Len == nil || len(m.Len.Init()) != 0 || m.Cap != nil && len(m.Cap.Init()) != 0 {
		return extent{}, false
	}
	length := bound(m.Len, -1)
	capacity := bound(m.Cap, length)
	if length < 0 || capacity < length {
		return extent{}, false
	}
	return extent{length, capacity}, true
}

func fixedDimensions(m *ir.MakeExpr) (length, capacity int64, ok bool) {
	size, ok := constantMake(m)
	if !ok || !validFixedSize(uint64(size.capacity), uint64(m.Type().Elem().Size())) {
		return 0, 0, false
	}
	return size.length, size.capacity, true
}

func lowerFixedFactory(pkg *ir.Package, fn *ir.Func) bool {
	ret := fixedReturn(fn)
	if ret == nil {
		return false
	}
	m, ok := ret.Results[0].(*ir.MakeExpr)
	if !ok || m.Op() != ir.OMAKESLICE || !types.Identical(m.Type(), fn.Type().Result(0).Type) {
		return false
	}
	length, capacity, ok := fixedDimensions(m)
	if !ok {
		return false
	}
	elem := m.Type().Elem()
	if pkg.OwnershipFixedLengths == nil {
		pkg.OwnershipFixedLengths = make(map[*ir.Func]int64)
	}
	pkg.OwnershipFixedLengths[fn] = length
	pos := m.Pos()
	array := types.NewArray(elem, capacity)
	p := typecheck.Call(pos, typecheck.LookupRuntime("ownershipAlloc", array), []ir.Node{ir.NewUintptr(pos, array.Size())}, false)
	ret.Results[0] = typecheck.Expr(ir.NewSliceExpr(pos, ir.OSLICE, p, nil, ir.NewInt(pos, length), nil))
	return true
}

// Check the concrete runtime call and all three components of the result
// from the lowered body. Local callers may only rely on this derived fact.
func fixedFactorySummary(fn *ir.Func) (ir.OwnershipSummary, bool) {
	var none ir.OwnershipSummary
	ret := fixedReturn(fn)
	if ret == nil {
		return none, false
	}
	s, ok := ret.Results[0].(*ir.SliceExpr)
	if !ok || s.Op() != ir.OSLICEARR || s.Low != nil || s.Max != nil || s.High == nil ||
		len(s.High.Init()) != 0 || !types.Identical(s.Type(), fn.Type().Result(0).Type) {
		return none, false
	}
	p, ok := s.X.(*ir.CallExpr)
	if !ok || borrowRuntimeCall(p) != "ownershipAlloc" || len(p.Init()) != 0 || len(p.Args) != 1 ||
		len(p.Args[0].Init()) != 0 || !p.Args[0].Type().IsUintptr() || !p.Type().IsPtr() || !p.Type().Elem().IsArray() {
		return none, false
	}
	array := p.Type().Elem()
	length := bound(s.High, -1)
	fact := ir.OwnershipSummary{Result: fixedSliceResult, SliceLen: uint64(length), SliceCap: uint64(array.NumElem()), ElemBytes: uint64(array.Elem().Size())}
	if !types.Identical(array.Elem(), s.Type().Elem()) || length < 0 || length > array.NumElem() ||
		!validFixedSummary(fn, fact) || bound(p.Args[0], -1) != array.Size() {
		return none, false
	}
	return fact, true
}

func fixedCallee(call *ir.CallExpr) (ir.OwnershipSummary, bool) {
	f, ok := call.Fun.(*ir.Name)
	if call.Op() != ir.OCALLFUNC || !ok || f.Class != ir.PFUNC || f.Func == nil || len(call.Init()) != 0 || !scalarArguments(call, f.Type()) {
		return ir.OwnershipSummary{}, false
	}
	fact := typecheck.Target.OwnershipSummaries[f.Func]
	return fact, fact.Result == fixedSliceResult && validFixedSummary(f.Func, fact) && types.Identical(call.Type(), f.Type().Result(0).Type)
}

func fixedHost(fn *ir.Func) bool {
	if fn.OClosure != nil || fn.Wrapper() || fn.IsPackageInit() || fn.RangeParent != nil ||
		len(fn.Body) == 0 || !scalarResults(fn.Type()) && ownedText(fn) == nil && !returnsOwnedSlice(fn) && !frameErrorResults(fn) && !returnsBorrowedViews(fn) {
		return false
	}
	for _, f := range fn.Type().RecvParams() {
		// A word exchange can suspend the frame, but cannot transfer
		// any part of its storage. Audit the cancellation exit as well.
		if f.Type.IsChan() && frameElement(f.Type.Elem()) && handoffWorker(fn) {
			continue
		}
		// A borrowed table is never acquired by this frame. The
		// separate key proof must cover all exits from the frame.
		if f.Type.IsMap() && mapFormal(fn, f) != nil {
			continue
		}
		// A read-only list of strings can only lend immutable bytes.
		if !copyResult(f.Type) && !EmptyStruct(f.Type) && !pointer(f.Type) && !view(f.Type) && !stringList(f.Type) && !borrowedRecord(f.Type) {
			return false
		}
	}
	return !ir.Any(fn, func(n ir.Node) bool {
		switch n.Op() {
		case ir.OCLOSURE:
			for _, v := range n.(*ir.ClosureExpr).Func.ClosureVars {
				if !scalar(v.Type()) {
					return true
				}
			}
		case ir.ODEFER:
			if end, deferred := channelClose(n); deferred && end != nil && frameScheduler(fn) && frameElement(end.X.Type().Elem()) {
				return false // the channel protocol verifies exclusive close rights
			}
			// Scalars are copied at registration. A recovery handler
			// may also borrow a scalar slot for the entire frame. Its
			// address cannot designate any part of a slice allocation.
			call, ok := n.(*ir.GoDeferStmt).Call.(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC && call.Op() != ir.OPRINT && call.Op() != ir.OPRINTLN {
				return true
			}
			for i, v := range call.Args {
				// A direct method can defer release of its pointer-free
				// receiver. The defer checker pins that separate loan.
				if i == 0 && pointer(v.Type()) {
					if target := directTarget(call); target != nil && len(target.Dcl) > 0 && localSyncReceiver(target.Dcl[0]) {
						continue
					}
				}
				if p, ok := v.(*ir.Name); ok && p.Class == ir.PAUTO && p.Curfn == fn && view(p.Type()) {
					// Only declarations with an independently verified
					// allocation and an exact saved header can register.
					continue
				}
				if scalar(v.Type()) || staticText(v) {
					continue
				}
				a, ok := v.(*ir.AddrExpr)
				if !ok || a.Op() != ir.OADDR || len(a.Init()) != 0 {
					return true
				}
				x, ok := a.X.(*ir.Name)
				if !ok || x.Curfn != fn || !scalar(x.Type()) || x.Class != ir.PAUTO && x.Class != ir.PPARAM && x.Class != ir.PPARAMOUT {
					return true
				}
			}
		case ir.OSELECT:
			return !frameScheduler(fn)
		case ir.OGO:
			// The launch plan checks captures independently. Channel
			// operations need a corresponding frame audit as well.
			target := directTarget(n.(*ir.GoDeferStmt).Call)
			if !frameScheduler(fn) || !handoffWorker(target) {
				return true
			}
			for _, param := range WorkerParams(target) {
				if param.Type.IsChan() && !frameElement(param.Type.Elem()) {
					return true
				}
			}
		case ir.OGOTO:
			return true
		}
		return false
	})
}

func (c *checker) adoptFixed(as *ir.AssignStmt, p *ir.Name, call *ir.CallExpr, direct bool) {
	fact, ok := fixedCallee(call)
	sized := typecheck.Target.OwnershipSliceMakes[call]
	fresh := ownedSliceCall(call)
	dynamic := sized != nil || cloneCallee(call) || fresh
	if !ok && !dynamic {
		if f, ok := call.Fun.(*ir.Name); ok && f.Class == ir.PFUNC {
			reject(call, "no fixed slice certificate for "+f.Sym().String())
		} else {
			reject(call, "fixed slice result requires a direct certified factory")
		}
		return
	}
	if !direct || p.Defn != as || c.live[p] != 0 || c.frame[p] != as ||
		p.Addrtaken() || !types.Identical(p.Type(), call.Type()) {
		reject(as, "fixed slice result requires a local declaration in a synchronous scalar function")
		return
	}
	// An invalid size fails before adoption. Only earlier owners belong
	// to the unwind suffix, even on a later iteration of the same loop.
	var guard *ir.IfStmt
	var initial extent
	n, k := variableSlice(sized)
	if n != nil {
		var ok bool
		initial, guard, ok = c.checkSliceSize(as, sized, n, k, c.canGuard(direct))
		if !ok {
			reject(sized, "cannot prove nonnegative slice length, sufficient capacity and bounded allocation size")
			return
		}
	}
	if _, grows := c.growing[p]; grows || dynamic || c.resultSlices.Has(p) {
		c.seedSlice(as, p, call)
	}
	recordFrameCall(c.fn, p, call, guard)
	if sized != nil {
		c.value(call.Args[0])
		c.value(call.Args[1])
	} else {
		c.checkedCall(call, false)
	}
	c.declare(p)
	c.trackSlice(p, int64(fact.SliceCap*fact.ElemBytes))
	if size, fixed := constantMake(sized); fixed {
		c.setExtent(p, size)
	} else if n != nil {
		invariant := c.moveLengths[p]
		if src, extra := c.allocationLength(n); src != nil && (invariant != nil || !c.resliced[p] && !ir.Reassigned(p)) {
			c.lengthOrder = append(c.lengthOrder, lengthPair{short: src, long: p, rate: 1, extra: extra})
			initial.length = max(initial.length, extra)
			initial.capacity = max(initial.capacity, extra)
		}
		if invariant != nil {
			invariant.minimum = initial.length
		}
		c.setExtent(p, initial)
	} else if fresh {
		c.resultExtent(p, resultLengthSource(typecheck.Target, call, 0))
	} else if dynamic {
		source := call.Args[len(call.Args)-1]
		empty := false
		if sized != nil {
			source = sizedSource(sized)
			empty = sized.Cap != nil
		}
		count := c.minimumLength(source)
		e := extent{length: count, capacity: count}
		if empty {
			e.length = 0
		} else if x, ok := source.(*ir.Name); ok && !x.IsClosureVar() && !ir.Reassigned(x) {
			c.recordResultLength(p, x, count)
		}
		c.setExtent(p, e)
	} else {
		// The only permitted update of this header is a self-append.
		// The post-escape audit rechecks both bounds and this call.
		c.setExtent(p, extent{length: int64(fact.SliceLen), capacity: int64(fact.SliceCap)})
	}
}

func (c *checker) trackSlice(p *ir.Name, bytes int64) {
	if c.fixed == nil {
		c.fixed = make(map[*ir.Name]int64)
	}
	c.fixed[p] = bytes
	c.heap = append(c.heap, p)
}

func (c *checker) seedSlice(as ir.Stmt, p *ir.Name, call *ir.CallExpr) {
	if c.growing == nil {
		c.growing = make(map[*ir.Name]*ir.Name)
	}
	// A full definition precedes the field stores so the record is
	// dead on entry even when control returns before the first append.
	record := c.sliceRecord(p)
	recordSliceStorage(call, record)
	as.PtrInit().Append(typecheck.Stmt(ir.NewAssignStmt(as.Pos(), record, nil)))
}

// CheckFixedSlices rechecks factory and caller bodies after inlining,
// escape analysis and slice optimization, before publishing any proof.
func CheckFixedSlices(pkg *ir.Package, optimize bool) {
	checkFixedFactories(pkg)
	checkFixedConsumers(pkg, optimize, reject)
	if optimize && base.Errors() == 0 {
		for _, fn := range pkg.Funcs {
			lowerViewClips(fn)
			lowerSliceEqual(fn)
		}
	}
}

// Re-derive the local certificate from the final body and compare it with
// the promise used to lower callers, including the source result length.
func verifiedFixedFactory(fn *ir.Func, expected ir.OwnershipSummary, length int64) (ir.OwnershipSummary, bool) {
	actual, ok := fixedFactorySummary(fn)
	return actual, ok && actual.SliceCap == expected.SliceCap && actual.ElemBytes == expected.ElemBytes &&
		expected.Result == fixedSliceResult && actual.SliceLen == expected.SliceLen && int64(actual.SliceLen) == length
}

func checkFixedFactories(pkg *ir.Package) {
	if len(pkg.OwnershipFixedLengths) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		length, pending := pkg.OwnershipFixedLengths[fn]
		if !pending {
			continue
		}
		expected := pkg.OwnershipSummaries[fn]
		delete(pkg.OwnershipSummaries, fn)
		actual, ok := verifiedFixedFactory(fn, expected, length)
		if !ok {
			reject(fn, "fixed slice allocation proof changed during compilation")
			continue
		}
		delete(pkg.OwnershipFixedLengths, fn)
		// Verification replaces only the allocation facts. All parameters
		// are scalars, so the required formal bitmap has no set bits.
		actual.SliceField = expected.SliceField
		actual.ReadOnly = make([]byte, (fn.Type().NumParams()+7)/8)
		saveSummary(pkg, fn, actual)
		if base.Flag.LowerM > 1 {
			base.WarnfAt(fn.Pos(), "ownership: verified fixed slice result of %v (%d bytes)", fn, actual.SliceCap*actual.ElemBytes)
		}
	}
	if len(pkg.OwnershipFixedLengths) != 0 && base.Errors() == 0 {
		base.Errorf("ownership: missing fixed slice factory after escape analysis")
	}
}

// An error certificate proves both trailing strings refer to static
// storage. Earlier results must be copied by value and cannot contain
// an alias into the frame, even inside an array or struct.
func frameErrorResults(fn *ir.Func) bool {
	if fn == nil || !typecheck.Target.OwnershipSummaries[fn].ErrorResult || !checkedErrorSignature(fn.Type()) {
		return false
	}
	sig := fn.Type()
	for _, field := range sig.Results()[:sig.NumResults()-2] {
		if !scalar(field.Type) && !smallAggregate(field.Type) {
			return false
		}
	}
	return true
}
