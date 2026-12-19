// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A constructor can move the old head into the sole recursive field.
// All other inputs are copied by value. The body is rechecked at each
// package boundary, so a signature alone never authorizes the transfer.
func chainParam(fn *ir.Func) int {
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.NumResults() != 1 || sig.Result(0).Sym != nil ||
		fn.Wrapper() || fn.OClosure != nil || fn.Inl != nil {
		return -1
	}
	// Generic bodies can have multiple producers, but the literal is
	// checked and reconstructed separately in each one.
	if sig.HasShape() {
		if !fn.Dupok() || !shapeFunction(sig) {
			return -1
		}
	} else if fn.Dupok() {
		return -1
	}
	t := sig.Result(0).Type
	if !t.IsPtr() || t.Sym() != nil || !t.Elem().IsStruct() || t.Elem().NumFields() < 2 || !recordType(t.Elem()) {
		return -1
	}
	link := -1
	for i, p := range sig.Params() {
		if i == 0 && sig.HasShape() || scalar(p.Type) {
			continue
		}
		if link >= 0 || !types.IdenticalStrict(p.Type, t) {
			return -1
		}
		link = i
	}
	return link
}

func chainConstructor(fn *ir.Func) *ir.AddrExpr {
	link := chainParam(fn)
	if link < 0 || ir.IsIntrinsicSym(fn.Sym()) || !fn.Type().HasShape() && !concreteBody(fn) {
		return nil
	}
	lit := returnedLiteral(fn)
	if lit == nil || lit.Prealloc != nil {
		return nil
	}
	addr := fn.Body[0].(*ir.ReturnStmt).Results[0].(*ir.AddrExpr)
	if addr.Prealloc != nil {
		return nil
	}
	var next *types.Field
	for _, field := range lit.Type().Fields() {
		if field.Sym == nil || field.Sym.IsBlank() {
			return nil
		}
		switch {
		case types.IdenticalStrict(field.Type, addr.Type()):
			if next != nil {
				return nil
			}
			next = field
		case scalar(field.Type):
		case !fn.Type().HasShape() && lit.Type().NumFields() == 2 && pointer(field.Type) && scalar(field.Type.Elem()):
		default:
			return nil
		}
	}
	linked := false
	for _, elem := range lit.List {
		kv, ok := elem.(*ir.StructKeyExpr)
		if !ok || len(kv.Init()) != 0 || !types.IdenticalStrict(kv.Field.Type, kv.Value.Type()) {
			return nil
		}
		v := kv.Value
		if kv.Field == next {
			if linked || len(v.Init()) != 0 || v != fn.Type().Param(link).Nname {
				return nil
			}
			linked = true
			continue
		}
		if init := newInitializer(fn, v); init != nil {
			v = init.Y
		}
		if !scalar(v.Type()) || len(v.Init()) != 0 {
			return nil
		}
		if v.Op() == ir.OLITERAL {
			continue
		}
		x, ok := v.(*ir.Name)
		if !ok || x.Curfn != fn || x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() {
			return nil
		}
	}
	if !linked {
		return nil
	}
	return addr
}

// Scalar arguments are evaluated together in source order. They cannot
// change the saved head: its address and all captures are forbidden.
func chainCall(fn *ir.Func, as *ir.AssignStmt, target *ir.Func, link int) *ir.CallExpr {
	x := recordLocal(fn, as)
	if x == nil || !types.Identical(x.Type(), target.Type().Result(0).Type) {
		return nil
	}
	if as.Def {
		if x.Defn != as || !recordDecl(as, x) {
			return nil
		}
	} else if len(as.Init()) != 0 {
		return nil
	}
	call := directRecordCall(as, target)
	if call == nil {
		return nil
	}
	if target.Type().HasShape() {
		c := checker{fn: fn}
		if !c.dictionaryArg(call, target, call.Args[0]) || !types.IdenticalStrict(call.Type(), x.Type()) {
			return nil
		}
		for i, v := range call.Args[1:] {
			if !types.Identical(v.Type(), target.Type().Param(i+1).Type) {
				return nil
			}
		}
	}
	arg := call.Args[link]
	if len(arg.Init()) != 0 || !types.IdenticalStrict(arg.Type(), x.Type()) || !ir.IsNil(arg) && (as.Def || arg != x) {
		return nil
	}
	return call
}

// The shape and the caller can use different named instantiations.
// Rebuild each key against the caller's actual field at the same
// position. A pointer-shaped type parameter is never a recursive link.
func specializeChain(addr *ir.AddrExpr, result *types.Type) bool {
	if !result.IsPtr() || !result.Elem().IsStruct() || !types.Identical(addr.Type(), result) {
		return false
	}
	lit := addr.X.(*ir.CompLitExpr)
	src, dst := lit.Type(), result.Elem()
	if src.NumFields() != dst.NumFields() {
		return false
	}
	for _, elem := range lit.List {
		kv := elem.(*ir.StructKeyExpr)
		i := slices.Index(src.Fields(), kv.Field)
		if i < 0 {
			return false
		}
		f := dst.Field(i)
		if f.Sym != kv.Field.Sym || !types.IdenticalStrict(kv.Value.Type(), f.Type) {
			return false
		}
		if !scalar(f.Type) && !types.IdenticalStrict(f.Type, result) {
			return false
		}
		kv.Field = f
	}
	lit.SetType(dst)
	addr.SetType(result)
	return true
}
