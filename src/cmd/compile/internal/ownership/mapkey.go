// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A caller keeps its borrowed inputs live until this frame has dropped
// its local maps. A pointer key records identity only. It gives the table
// no right to read the pointee, free it or hand the pointer back to Go.
// Keep such maps out of ScalarMapType: even a synchronous call must not
// be able to extend the lifetime of its keys by writing a caller's map.
func borrowedKey(fn *ir.Func, key ir.Node) bool {
	if fn == nil || key == nil || key.Type() == nil || !pointer(key.Type()) || key.Type().HasShape() || key.Type().Elem().Size() == 0 || len(key.Init()) != 0 {
		return false
	}
	if ir.IsNil(key) {
		return true
	}
	p, ok := key.(*ir.Name)
	if !ok || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() || p.IsClosureVar() {
		return false
	}
	for _, param := range fn.Type().RecvParams() {
		if param.Nname == p {
			return types.Identical(param.Type, p.Type()) && !ir.Reassigned(p)
		}
	}
	return false
}

func (c *checker) checkMapKey(key ir.Node) {
	if !key.Type().IsPtr() {
		c.wordOperand(key)
		return
	}
	p, _ := key.(*ir.Name)
	if !borrowedKey(c.fn, key) || p != nil && c.live[p] != -1 {
		reject(key, "pointer map key requires nil or a stable borrowed parameter")
	}
}

// ValidPointerMapKey checks the conversion inserted by mapKeyTemp.
// The representation must still come directly from a borrowed input
// or nil, with no new effects or descriptor operands.
func ValidPointerMapKey(fn *ir.Func, key ir.Node) bool {
	conv, ok := key.(*ir.ConvExpr)
	return ok && conv.Op() == ir.OCONVNOP && conv.Type() == types.Types[types.TUNSAFEPTR] &&
		len(conv.Init()) == 0 && conv.TypeWord == nil && conv.SrcRType == nil && conv.ElemRType == nil && conv.ElemElemRType == nil &&
		borrowedKey(fn, conv.X)
}
