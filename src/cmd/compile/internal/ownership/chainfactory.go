// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

func chainParam(fn *ir.Func) int {
	link, _ := constructorParams(fn)
	return link
}

func chainConstructor(fn *ir.Func) *ir.AddrExpr {
	link := chainParam(fn)
	if link < 0 || ir.IsIntrinsicSym(fn.Sym()) || !fn.Type().HasShape() && !concreteBody(fn) {
		return nil
	}
	lit := returnedLiteral(fn)
	if lit == nil || lit.Prealloc != nil || lit.Type().NumFields() < 2 {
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
