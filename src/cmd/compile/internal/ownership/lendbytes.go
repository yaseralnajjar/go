// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Escape analysis may already have changed the conversion to a
// temporary. Check the loan even when it made the same optimization.
func stringBytes(conv *ir.ConvExpr) bool {
	return conv.Op() == ir.OSTR2BYTES || conv.Op() == ir.OSTR2BYTESTMP
}

// A conversion can be removed only when its operand is the entire
// computation. In particular, do not drop an implicit type operand.
func bareConversion(conv *ir.ConvExpr) bool {
	return len(conv.Init()) == 0 && !conv.NonNil() && len(conv.X.Init()) == 0 &&
		conv.TypeWord == nil && conv.SrcRType == nil && conv.ElemRType == nil && conv.ElemElemRType == nil
}

// A string conversion with no hidden work can expose its operand to
// a synchronous reader. A named slice must still have byte elements.
func byteConversion(conv *ir.ConvExpr) bool {
	return stringBytes(conv) && bareConversion(conv) &&
		conv.Type().IsSlice() && types.Identical(conv.Type().Elem(), types.Types[types.TUINT8]) &&
		conv.X.Type().IsString()
}

// A string's bytes can serve as the only argument to an immediate
// reader. With no other arguments there is no sibling evaluation or
// second projection through which the callee could observe aliasing.
func immediateBytes(fn *ir.Func, call *ir.CallExpr, conv *ir.ConvExpr) bool {
	if directTarget(call) == nil || call.GoDefer || call.IsDDD || call.DeferAt != nil || call.RType != nil ||
		len(call.KeepAlive) != 0 || len(call.Init()) != 0 || len(call.Args) != 1 || call.Args[0] != conv ||
		!byteConversion(conv) {
		return false
	}
	return byteSource(fn, conv)
}

func byteSource(fn *ir.Func, conv *ir.ConvExpr) bool {
	if x, ok := conv.X.(*ir.Name); ok {
		return x.Curfn == fn && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) && !x.Addrtaken() && !x.IsClosureVar()
	}
	return conv.X.Op() == ir.OLITERAL
}

func (c *checker) lendStringBytes(call *ir.CallExpr, conv *ir.ConvExpr) bool {
	if !immediateBytes(c.fn, call, conv) {
		return false
	}
	c.value(conv.X)
	call.NoInline = true
	c.recordByteView(ir.OwnershipByteView{Conv: conv, Source: conv.X}, call, 0)
	return true
}

// A range keeps its own header until loop exit and can expose only
// a copied byte and index. Its temporary slice has no source name
// through which the backing store or capacity could be observed.
func (c *checker) rangeBytes(loop *ir.RangeStmt) (*ir.Name, bool) {
	conv, ok := loop.X.(*ir.ConvExpr)
	if !ok || !byteConversion(conv) || !byteSource(c.fn, conv) {
		return nil, false
	}
	c.value(conv.X)
	c.recordByteView(ir.OwnershipByteView{Conv: conv, Source: conv.X}, loop, 0)
	if x, ok := conv.X.(*ir.Name); ok && c.strings[x] != nil {
		return x, true
	}
	return nil, true
}

// Read-only access and capacity independence are separate obligations.
// The scalar result cannot keep a view alive past the return edge.
func validStringBytes(fn *ir.Func, v ir.OwnershipByteView, fact ir.OwnershipSummary) bool {
	if v.Index != 0 || v.Base != nil || v.Source != v.Conv.X || v.Low != nil || v.High != nil || v.Max != nil {
		return false
	}
	if loop, ok := v.Use.(*ir.RangeStmt); ok {
		return v.Target == nil && loop.X == v.Conv && byteConversion(v.Conv) && byteSource(fn, v.Conv)
	}
	call, ok := v.Use.(*ir.CallExpr)
	if !ok || v.Target == nil || directTarget(call) != v.Target || !immediateBytes(fn, call, v.Conv) {
		return false
	}
	sig := v.Target.Type()
	return sig.NumParams() == 1 && types.Identical(sig.Param(0).Type, v.Conv.Type()) && scalarResults(sig) &&
		readsParam(fact.ReadOnly, 0) && fact.ElementsOnly && validElementsSignature(v.Target, fact)
}
