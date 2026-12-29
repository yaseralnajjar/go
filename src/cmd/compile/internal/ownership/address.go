// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Both operands must borrow a live backing store for just this
// comparison. Check the same bounds and loans as an element read.
// Neither an address nor its integer representation can escape.
func (c *checker) compareAddresses(n *ir.BinaryExpr) bool {
	x, y := n.X, n.Y
	if x.Type().IsUintptr() && y.Type().IsUintptr() {
		x, y = addressPointer(x), addressPointer(y)
	}
	left, right := addressElement(x), addressElement(y)
	if left == nil || right == nil {
		return false
	}
	c.place(left)
	c.place(right)
	return true
}

func addressPointer(n ir.Node) ir.Node {
	word, ok := n.(*ir.ConvExpr)
	if !ok || len(word.Init()) != 0 || !word.X.Type().IsUnsafePtr() {
		return nil
	}
	ptr, ok := word.X.(*ir.ConvExpr)
	if !ok || len(ptr.Init()) != 0 || !ptr.X.Type().IsPtr() {
		return nil
	}
	return ptr.X
}

func addressElement(n ir.Node) *ir.IndexExpr {
	addr, ok := n.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 {
		return nil
	}
	elem, ok := addr.X.(*ir.IndexExpr)
	if !ok || elem.Op() != ir.OINDEX || elem.X.Op() != ir.ONAME || !view(elem.X.Type()) || elem.Type().Size() == 0 || !addressIndex(elem.Index) {
		return nil
	}
	return elem
}

// No call or suspension may intervene between the two observations.
// In particular a saved uintptr would not follow a growing stack.
func addressIndex(n ir.Node) bool {
	if len(n.Init()) != 0 {
		return false
	}
	switch n.Op() {
	case ir.ONAME, ir.OLITERAL:
		return true
	case ir.OLEN, ir.OCAP:
		x := n.(*ir.UnaryExpr).X
		return x.Op() == ir.ONAME && len(x.Init()) == 0
	case ir.OADD, ir.OSUB, ir.OMUL:
		v := n.(*ir.BinaryExpr)
		return addressIndex(v.X) && addressIndex(v.Y)
	}
	return false
}
