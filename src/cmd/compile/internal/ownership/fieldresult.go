// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// fieldResults propagates the origin of a projected borrow backwards
// through direct returns. A local edge is evidence only when its chain
// ends at a projection or a checked import. A cycle proves nothing.
// Rebuild the graph after lowering without using any local summaries.
func fieldResults(pkg *ir.Package, funcs []*ir.Func) map[*ir.Func]uint64 {
	offsets := make(map[*ir.Func]uint64)
	callers := make(map[*ir.Func][]*ir.Func)
	for _, fn := range funcs {
		p, result := fieldReturn(fn)
		if p == nil {
			continue
		}
		switch v := result.(type) {
		case *ir.AddrExpr:
			if off, ok := fieldResultOffset(v, p); ok {
				offsets[fn] = off
			}
		case *ir.CallExpr:
			target := directTarget(v)
			if target == nil || !fieldResultSignature(target) || fieldArgument(v, target) != p {
				continue
			}
			if target.Sym().Pkg == types.LocalPkg || !exportableGetter(target) {
				callers[target] = append(callers[target], fn)
				continue
			}
			fact := pkg.OwnershipSummaries[target]
			if target.Sym().Pkg.Direct && fact.Result == fieldResult && validFieldResult(target, fact) {
				offsets[fn] = fact.FieldOffset
			}
		}
	}
	if len(callers) == 0 {
		return offsets
	}
	// Every caller has exactly one edge. A work list keeps the cost
	// linear even when the wrappers occur in reverse dependency order.
	var work []*ir.Func
	for fn := range offsets {
		work = append(work, fn)
	}
	for i := 0; i < len(work); i++ {
		fn := work[i]
		for _, caller := range callers[fn] {
			// In particular, check the concrete layout at a shape boundary.
			if !fieldResultLayout(caller, offsets[fn]) {
				continue
			}
			offsets[caller] = offsets[fn]
			work = append(work, caller)
		}
	}
	return offsets
}

// Instantiations and their generated adapters are checked in every
// package that emits them. Never import a proof about a shared body.
func exportableGetter(fn *ir.Func) bool {
	return !fn.Type().HasShape() && !fn.Wrapper()
}

func fieldReturn(fn *ir.Func) (*ir.Name, ir.Node) {
	if len(fn.Body) != 1 || !fieldResultSignature(fn) {
		return nil, nil
	}
	if exportableGetter(fn) {
		if !concreteBody(fn) {
			return nil, nil
		}
	} else if fn.OClosure != nil || fn.Pragma&^(ir.Noinline|ir.Nosplit) != 0 {
		return nil, nil
	}
	p, _ := fn.Type().Param(firstDataParam(fn)).Nname.(*ir.Name)
	if p == nil || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() {
		return nil, nil
	}
	result := singleReturn(fn.Body[0])
	if result == nil || !types.Identical(result.Type(), fn.Type().Result(0).Type) {
		return nil, nil
	}
	if fn.Wrapper() {
		if target := directTarget(result); target == nil || !target.Type().HasShape() {
			return nil, nil
		}
	}
	return p, result
}

// A projected pointer cannot stand in for the containing allocation,
// even for a field at offset zero.
func fieldResultOffset(addr *ir.AddrExpr, p *ir.Name) (uint64, bool) {
	if addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.Prealloc != nil {
		return 0, false
	}
	l := projectionRange(addr.X, nil)
	if l.root != p || l.lo < 0 || l.hi-l.lo != addr.X.Type().Size() {
		return 0, false
	}
	offset := uint64(l.lo)
	return offset, validFieldOffset(p.Type().Elem(), addr.X.Type(), offset)
}

func fieldResultSignature(fn *ir.Func) bool {
	sig := fn.Type()
	i := firstDataParam(fn)
	if fn.Wrapper() && (!fn.Dupok() || sig.HasShape()) {
		return false
	}
	if fn.Sym().Linkname != "" || sig.Recv() != nil || sig.IsVariadic() ||
		sig.NumParams() != i+1 || sig.NumResults() != 1 || sig.Result(0).Sym != nil {
		return false
	}
	if sig.HasShape() && (sig.Param(0).Sym == nil || sig.Param(0).Sym.Name != typecheck.LocalDictName) {
		return false
	}
	p, r := sig.Param(i), sig.Result(0)
	return borrowFormal(p) && fieldTypes(p.Type, r.Type)
}

// The source is never copied. An array can contain many small
// elements without changing the cost of checking one index.
func fieldTypes(in, out *types.Type) bool {
	if !pointer(in) || !pointer(out) || !packageField(out.Elem()) {
		return false
	}
	t := in.Elem()
	return !t.IsShape() && (t.IsStruct() && packageField(t) || t.IsArray() && validOwnedBytes(t.Size()) && packageField(t.Elem()))
}

// An imported offset must name a real subobject of the exact result
// type. Merely fitting inside the allocation would allow interior bytes
// of a scalar, a different field type or alignment padding.
func validFieldOffset(t, result *types.Type, offset uint64) bool {
	for {
		if t.Size() <= 0 || offset >= uint64(t.Size()) {
			return false
		}
		switch {
		case t.IsArray():
			t = t.Elem()
			if t.Size() <= 0 {
				return false
			}
			offset %= uint64(t.Size())
		case t.IsStruct():
			var child *types.Type
			for _, f := range t.Fields() {
				if start := uint64(f.Offset); offset >= start && offset-start < uint64(f.Type.Size()) {
					offset -= start
					child = f.Type
					break
				}
			}
			if child == nil {
				return false
			}
			t = child
		default:
			return false
		}
		if offset == 0 && types.Identical(t, result) {
			return true
		}
	}
}

func validFieldResult(fn *ir.Func, fact ir.OwnershipSummary) bool {
	return fieldResultSignature(fn) && allZero(fact.ReadOnly) && fieldResultLayout(fn, fact.FieldOffset)
}

func fieldResultLayout(fn *ir.Func, offset uint64) bool {
	sig := fn.Type()
	return validFieldOffset(sig.Param(firstDataParam(fn)).Type.Elem(), sig.Result(0).Type.Elem(), offset)
}

func fieldGetter(v ir.Node) *ir.Func {
	if fn := directTarget(v); fn != nil && typecheck.Target != nil && typecheck.Target.OwnershipSummaries[fn].Result == fieldResult {
		return fn
	}
	return nil
}

// Inference and checking both require a direct call on a named owner.
func fieldArgument(call *ir.CallExpr, fn *ir.Func) *ir.Name {
	i := firstDataParam(fn)
	if len(call.Args) != i+1 || call.IsDDD || call.GoDefer || call.RType != nil || call.DeferAt != nil ||
		len(call.KeepAlive) != 0 || len(call.Init()) != 0 || call.Fun != fn.Nname {
		return nil
	}
	p, ok := call.Args[i].(*ir.Name)
	if !ok || p.IsClosureVar() || p.Addrtaken() || !types.Identical(p.Type(), fn.Type().Param(i).Type) ||
		!types.Identical(call.Type(), fn.Type().Result(0).Type) {
		return nil
	}
	if fn.Type().HasShape() {
		if p.Curfn == nil || !fieldTypes(p.Type(), call.Type()) || !(&checker{fn: p.Curfn}).dictionaryArg(call, fn, call.Args[0]) {
			return nil
		}
	}
	return p
}

// Keeping this separate from relaySource prevents a projected pointer
// from acquiring the right to move or release the containing object.
func fieldResultLoan(call *ir.CallExpr, fn *ir.Func) loan {
	p := fieldArgument(call, fn)
	if p == nil {
		return loan{}
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	if !validFieldResult(fn, fact) {
		return loan{}
	}
	// A shape describes a family of instantiations. Check the offset
	// again in the caller's actual type before lending the field.
	if fn.Type().HasShape() && !validFieldOffset(p.Type().Elem(), call.Type().Elem(), fact.FieldOffset) {
		return loan{}
	}
	start := int64(fact.FieldOffset)
	return loan{root: p, lo: start, hi: start + call.Type().Elem().Size(), viaRelay: true}
}

// A field result is usable only where the caller expects a borrow.
// The getter itself only computes an address. Preserve the original
// root so writes and argument effects flow through it just as they
// would through an explicit field projection.
func (c *checker) fieldBorrow(call *ir.CallExpr, fn *ir.Func) loan {
	l := fieldResultLoan(call, fn)
	if !c.functions[fn] && (!exportableGetter(fn) || !fn.Sym().Pkg.Direct) || l.root == nil || l.root.Curfn != c.fn || c.borrowRoots[l.root] != nil {
		reject(call, "returned field requires a direct call on a named owner or parameter")
		return loan{}
	}
	if c.tables[l.root] != nil {
		reject(call, "cannot return a field of a frozen table row")
		return loan{}
	}
	if c.ownerAt(l.root, call).root == nil {
		return loan{}
	}
	return l
}
