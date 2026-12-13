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
func fixedSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.NumParams() != 0 || sig.NumResults() != 1 ||
		sig.HasShape() || fn.Dupok() || fn.Wrapper() || fn.OClosure != nil || fn.Inl != nil {
		return false
	}
	r := sig.Result(0)
	return r.Sym == nil && r.Type.IsSlice() && r.Type.Sym() == nil && scalar(r.Type.Elem())
}

func validFixedSize(capacity, width uint64) bool {
	// The compiler must be able to represent [capacity]E. Its size limit
	// also bounds the multiplication made by the reader of an archive.
	// runtime.maxAlloc on the supported linux/amd64 target is 1<<48.
	const maxAlloc = 1 << 48
	return capacity > 0 && (width == 1 || width == 2 || width == 4 || width == 8) &&
		types.MaxWidth > 0 && capacity <= min(uint64(types.MaxWidth-1), maxAlloc)/width
}

func validFixedSummary(fn *ir.Func, fact ir.OwnershipSummary) bool {
	return fixedSignature(fn) && validFixedSize(fact.SliceCap, fact.ElemBytes) &&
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

func lowerFixedFactory(pkg *ir.Package, fn *ir.Func) bool {
	ret := fixedReturn(fn)
	if ret == nil {
		return false
	}
	m, ok := ret.Results[0].(*ir.MakeExpr)
	if !ok || m.Op() != ir.OMAKESLICE || !types.Identical(m.Type(), fn.Type().Result(0).Type) {
		return false
	}
	if m.Len == nil || len(m.Len.Init()) != 0 || m.Cap != nil && len(m.Cap.Init()) != 0 {
		return false
	}
	length := bound(m.Len, -1)
	capacity := bound(m.Cap, length)
	elem := m.Type().Elem()
	if length < 0 || capacity < length || !validFixedSize(uint64(capacity), uint64(elem.Size())) {
		return false
	}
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
	fact := ir.OwnershipSummary{Result: fixedSliceResult, SliceCap: uint64(array.NumElem()), ElemBytes: uint64(array.Elem().Size())}
	if !types.Identical(array.Elem(), s.Type().Elem()) || length < 0 || length > array.NumElem() ||
		!validFixedSummary(fn, fact) || bound(p.Args[0], -1) != array.Size() {
		return none, false
	}
	return fact, true
}

func fixedCallee(call *ir.CallExpr) (ir.OwnershipSummary, bool) {
	f, ok := call.Fun.(*ir.Name)
	if call.Op() != ir.OCALLFUNC || !ok || f.Class != ir.PFUNC || f.Func == nil || len(call.Args) != 0 || len(call.Init()) != 0 {
		return ir.OwnershipSummary{}, false
	}
	fact := typecheck.Target.OwnershipSummaries[f.Func]
	return fact, fact.Result == fixedSliceResult && validFixedSummary(f.Func, fact) && types.Identical(call.Type(), f.Type().Result(0).Type)
}

func fixedHost(fn *ir.Func) bool {
	if !concreteBody(fn) || fn.IsPackageInit() || fn.RangeParent != nil {
		return false
	}
	for _, f := range fn.Type().RecvParamsResults() {
		if !scalar(f.Type) {
			return false
		}
	}
	return !ir.Any(fn, func(n ir.Node) bool {
		switch n.Op() {
		case ir.ODEFER, ir.OGO, ir.OSEND, ir.ORECV, ir.OSELECT, ir.OGOTO, ir.OLABEL, ir.OCLOSURE, ir.OMAKECHAN:
			return true
		}
		return false
	})
}

func (c *checker) adoptFixed(as *ir.AssignStmt, p *ir.Name, call *ir.CallExpr, direct bool) {
	fact, ok := fixedCallee(call)
	if !ok {
		if f, ok := call.Fun.(*ir.Name); ok && f.Class == ir.PFUNC {
			reject(call, "no fixed slice certificate for "+f.Sym().String())
		} else {
			reject(call, "fixed slice result requires a direct certified factory")
		}
		return
	}
	if !direct || c.depth != 1 || p.Defn != as || c.live[p] != 0 || !c.fixedHost ||
		p.Addrtaken() || !types.Identical(p.Type(), call.Type()) {
		reject(as, "fixed slice result requires a top-level local in a synchronous scalar function")
		return
	}
	if _, grows := c.growing[p]; grows {
		reject(p, "a returned fixed slice cannot grow")
		return
	}
	if typecheck.Target.OwnershipFixedCalls == nil {
		typecheck.Target.OwnershipFixedCalls = make(map[*ir.Func]map[*ir.CallExpr]*ir.Name)
	}
	calls := typecheck.Target.OwnershipFixedCalls[c.fn]
	if calls == nil {
		calls = make(map[*ir.CallExpr]*ir.Name)
		typecheck.Target.OwnershipFixedCalls[c.fn] = calls
	}
	calls[call] = p
	call.NoInline = true
	c.checkedCall(call, false)
	c.declare(p)
	if c.fixed == nil {
		c.fixed = make(map[*ir.Name]int64)
	}
	c.fixed[p] = int64(fact.SliceCap * fact.ElemBytes)
	c.heap = append(c.heap, p)
}

// CheckFixedSlices rechecks factory and caller bodies after inlining,
// escape analysis and slice optimization, before publishing any proof.
func CheckFixedSlices(pkg *ir.Package) {
	checkFixedFactories(pkg)
	checkFixedConsumers(pkg)
}

// Re-derive the local certificate from the final body and compare it with
// the promise used to lower callers, including the source result length.
func verifiedFixedFactory(fn *ir.Func, expected ir.OwnershipSummary, length int64) (ir.OwnershipSummary, bool) {
	actual, ok := fixedFactorySummary(fn)
	return actual, ok && actual.SliceCap == expected.SliceCap && actual.ElemBytes == expected.ElemBytes &&
		expected.Result == fixedSliceResult && bound(fixedReturn(fn).Results[0].(*ir.SliceExpr).High, -1) == length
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
		saveSummary(pkg, fn, actual)
		if base.Flag.LowerM > 1 {
			base.WarnfAt(fn.Pos(), "ownership: verified fixed slice result of %v (%d bytes)", fn, actual.SliceCap*actual.ElemBytes)
		}
	}
	if len(pkg.OwnershipFixedLengths) != 0 && base.Errors() == 0 {
		base.Errorf("ownership: missing fixed slice factory after escape analysis")
	}
}
