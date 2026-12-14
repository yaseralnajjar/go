// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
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

// largeSlice identifies constant makes beyond the implicit stack
// limit. Keep ordinary stack placement for smaller arrays. A large
// owner can lose its initial backing store on its very first append.
func largeSlice(m *ir.MakeExpr) (extent, bool) {
	if m == nil || m.Op() != ir.OMAKESLICE || len(m.Init()) != 0 || !view(m.Type()) || m.Len == nil || len(m.Len.Init()) != 0 || m.Cap != nil && len(m.Cap.Init()) != 0 {
		return extent{}, false
	}
	length := bound(m.Len, -1)
	capacity := bound(m.Cap, length)
	width := m.Type().Elem().Size()
	if length < 0 || capacity < length || !validFixedSize(uint64(capacity), uint64(width)) || capacity*width <= ir.MaxImplicitStackVarSize {
		return extent{}, false
	}
	return extent{length, capacity}, true
}

func ownedMake(m *ir.MakeExpr) bool {
	_, large := largeSlice(m)
	return large || sizedSource(m) != nil
}

func lowerSizedSlice(m *ir.MakeExpr) *ir.CallExpr {
	pos := m.Pos()
	var length, capacity ir.Node
	if size, large := largeSlice(m); large {
		length = ir.NewInt(pos, size.length)
		capacity = ir.NewInt(pos, size.capacity)
	} else {
		// Reading len of a named source twice has no side effects.
		src := sizedSource(m)
		capacity = typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, src))
		length = ir.NewInt(pos, 0)
		if m.Cap == nil {
			length = typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, src))
		}
	}
	elem := m.Type().Elem()
	makeSlice := typecheck.LookupRuntime("ownershipMakeSlice", elem)
	call := typecheck.Call(pos, makeSlice, ir.Nodes{length, capacity, ir.NewUintptr(pos, elem.Size())}, false).(*ir.CallExpr)
	call.SetType(m.Type())
	pkg := typecheck.Target
	if pkg.OwnershipSliceMakes == nil {
		pkg.OwnershipSliceMakes = make(map[*ir.CallExpr]*ir.MakeExpr)
	}
	pkg.OwnershipSliceMakes[call] = m
	return call
}

// Verify both header bounds and the allocation width after escape
// analysis. The frame verifier checks adoption and release separately.
func verifiedSizedSlice(call *ir.CallExpr, m *ir.MakeExpr) bool {
	if borrowRuntimeCall(call) != "ownershipMakeSlice" || len(call.Args) != 3 || call.GoDefer || call.IsDDD || len(call.Init()) != 0 || !types.Identical(call.Type(), m.Type()) {
		return false
	}
	length, capacity, width := call.Args[0], call.Args[1], call.Args[2]
	if len(length.Init()) != 0 || len(capacity.Init()) != 0 || len(width.Init()) != 0 || !width.Type().IsUintptr() || bound(width, -1) != m.Type().Elem().Size() {
		return false
	}
	if size, large := largeSlice(m); large {
		return bound(length, -1) == size.length && bound(capacity, -1) == size.capacity
	}
	src := sizedSource(m)
	isLength := func(v ir.Node) bool {
		n, ok := v.(*ir.UnaryExpr)
		return ok && n.Op() == ir.OLEN && n.X == src
	}
	return src != nil && isLength(capacity) && (m.Cap == nil && isLength(length) || m.Cap != nil && integerLiteral(length, 0))
}
