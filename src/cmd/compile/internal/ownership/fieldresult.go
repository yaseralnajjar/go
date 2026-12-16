// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A field result points into the caller's aggregate. Unlike an identity
// result it can never stand in for the allocation, even at offset zero.
// Restrict getters to one return, one source and one fixed location.
func fieldResultOffset(fn *ir.Func) (uint64, bool) {
	if !concreteBody(fn) || len(fn.Body) != 1 || !fieldResultSignature(fn) {
		return 0, false
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return 0, false
	}
	addr, ok := ret.Results[0].(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.Prealloc != nil {
		return 0, false
	}
	p, ok := fn.Type().Param(0).Nname.(*ir.Name)
	if !ok || p == nil || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() {
		return 0, false
	}
	l := projectionRange(addr.X, nil)
	if l.root != p || l.lo < 0 || l.hi-l.lo != addr.X.Type().Size() || !types.Identical(addr.Type(), fn.Type().Result(0).Type) {
		return 0, false
	}
	offset := uint64(l.lo)
	return offset, validFieldOffset(p.Type().Elem(), addr.X.Type(), offset)
}

func fieldResultSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if fn.Wrapper() || fn.Sym().Linkname != "" || sig.HasShape() || sig.Recv() != nil || sig.IsVariadic() ||
		sig.NumParams() != 1 || sig.NumResults() != 1 || sig.Result(0).Sym != nil {
		return false
	}
	p, r := sig.Param(0), sig.Result(0)
	if !borrowFormal(p) || !pointer(p.Type) || !pointer(r.Type) || !packageField(r.Type.Elem()) {
		return false
	}
	// The source is never copied. An array can contain many small
	// elements without changing the cost of checking one index.
	t := p.Type.Elem()
	return t.IsStruct() && packageField(t) || t.IsArray() && validOwnedBytes(t.Size()) && packageField(t.Elem())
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
	if !fieldResultSignature(fn) || !allZero(fact.ReadOnly) {
		return false
	}
	sig := fn.Type()
	return validFieldOffset(sig.Param(0).Type.Elem(), sig.Result(0).Type.Elem(), fact.FieldOffset)
}

func fieldGetter(v ir.Node) *ir.Func {
	if fn := directTarget(v); fn != nil && typecheck.Target != nil && typecheck.Target.OwnershipSummaries[fn].Result == fieldResult {
		return fn
	}
	return nil
}

// Inference and checking both require a direct call on a named owner.
// Keeping this separate from relaySource prevents a projected pointer
// from acquiring the right to move or release the containing object.
func fieldResultLoan(call *ir.CallExpr, fn *ir.Func) loan {
	if len(call.Args) != 1 || call.IsDDD || call.GoDefer || call.RType != nil || call.DeferAt != nil ||
		len(call.KeepAlive) != 0 || len(call.Init()) != 0 || call.Fun != fn.Nname {
		return loan{}
	}
	p, ok := call.Args[0].(*ir.Name)
	if !ok || p.IsClosureVar() || p.Addrtaken() || !types.Identical(p.Type(), fn.Type().Param(0).Type) ||
		!types.Identical(call.Type(), fn.Type().Result(0).Type) {
		return loan{}
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	if !validFieldResult(fn, fact) {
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
	if !c.functions[fn] && !fn.Sym().Pkg.Direct || l.root == nil || l.root.Curfn != c.fn || c.borrowRoots[l.root] != nil {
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
