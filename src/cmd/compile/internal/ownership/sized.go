// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
)

// sizedSource recognizes make([]T, len(src)) and make([]T, 0, len(src)).
// Restrict the new width so the size in bytes cannot exceed the size of
// existing storage. A string supplies one byte per element.
func sizedSource(m *ir.MakeExpr) *ir.Name {
	if m == nil || m.Op() != ir.OMAKESLICE || len(m.Init()) != 0 || !view(m.Type()) || !appendElement(m.Type().Elem()) {
		return nil
	}
	count := m.Len
	if m.Cap != nil {
		if !integerLiteral(m.Len, 0) {
			return nil
		}
		count = m.Cap
	}
	length, ok := count.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN || len(length.Init()) != 0 {
		return nil
	}
	src, ok := length.X.(*ir.Name)
	if !ok || src.IsClosureVar() {
		return nil
	}
	width := int64(1)
	if view(src.Type()) {
		width = src.Type().Elem().Size()
	} else if !src.Type().IsString() {
		return nil
	}
	if m.Type().Elem().Size() > width {
		return nil
	}
	return src
}

func lowerSizedSlice(m *ir.MakeExpr) *ir.CallExpr {
	pos := m.Pos()
	count := typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, sizedSource(m)))
	elem := m.Type().Elem()
	makeSlice := typecheck.LookupRuntime("ownershipMakeSlice", elem)
	call := typecheck.Call(pos, makeSlice, ir.Nodes{count, ir.NewUintptr(pos, elem.Size()), ir.NewBool(pos, m.Cap != nil)}, false).(*ir.CallExpr)
	call.SetType(m.Type())
	pkg := typecheck.Target
	if pkg.OwnershipSliceMakes == nil {
		pkg.OwnershipSliceMakes = make(map[*ir.CallExpr]*ir.MakeExpr)
	}
	pkg.OwnershipSliceMakes[call] = m
	return call
}

// The call must use the same length, element width and initial length
// policy as the original make. The frame verifier checks the guarded
// adoption and release independently.
func verifiedSizedSlice(call *ir.CallExpr, m *ir.MakeExpr) bool {
	src := sizedSource(m)
	if src == nil || borrowRuntimeCall(call) != "ownershipMakeSlice" || len(call.Args) != 3 || call.GoDefer || call.IsDDD ||
		len(call.Init()) != 0 || !types.Identical(call.Type(), m.Type()) {
		return false
	}
	count, ok := call.Args[0].(*ir.UnaryExpr)
	width, empty := call.Args[1], call.Args[2]
	return ok && count.Op() == ir.OLEN && count.X == src && len(count.Init()) == 0 &&
		len(width.Init()) == 0 && width.Type().IsUintptr() && bound(width, -1) == m.Type().Elem().Size() &&
		len(empty.Init()) == 0 && ir.IsConst(empty, constant.Bool) && ir.BoolVal(empty) == (m.Cap != nil)
}
