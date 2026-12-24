// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A call may read string(b) directly from b if the bytes cannot
// change between evaluation of the argument and return. Admit no
// other way for the call to reach mutable storage, including through
// the evaluation of a sibling argument. Check retention separately
// once the effects of all local callees are known.
func byteViewCall(call *ir.CallExpr) bool {
	if directTarget(call) == nil || call.GoDefer || len(call.Init()) != 0 {
		return false
	}
	if len(call.Args) == 1 {
		if conv, ok := call.Args[0].(*ir.ConvExpr); ok && stringBytes(conv) {
			return true
		}
	}
	for _, a := range call.Args {
		if !byteViewOperand(a) {
			return false
		}
	}
	return true
}

// A sibling operand cannot call user code or modify the source.
func byteViewOperand(a ir.Node) bool {
	if a == nil || a.Type() == nil || len(a.Init()) != 0 {
		return false
	}
	switch a.Op() {
	case ir.ONAME, ir.OLITERAL:
		return copyValue(a.Type())
	case ir.OBYTES2STR:
		_, ok := byteViewSource(a.(*ir.ConvExpr))
		return ok
	}
	return false
}

// A comparison cannot retain either operand. The other operand must
// also be free of side effects, including changes to the backing array.
func byteViewComparison(cmp *ir.BinaryExpr) bool {
	switch cmp.Op() {
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
	default:
		return false
	}
	return len(cmp.Init()) == 0 && byteViewOperand(cmp.X) && byteViewOperand(cmp.Y) &&
		cmp.X.Type().IsString() && cmp.Y.Type().IsString()
}

// A string switch compares its tag before entering any case body.
// Match walk's constant-case optimization and also rule out hidden
// initializers, which could change the bytes during dispatch.
func byteViewSwitch(sw *ir.SwitchStmt, conv *ir.ConvExpr) bool {
	if sw.Tag != conv || conv.Op() != ir.OBYTES2STR || len(conv.Init()) != 0 || len(sw.Compiled) != 0 {
		return false
	}
	for _, clause := range sw.Cases {
		if clause.Var != nil || len(clause.Init()) != 0 || len(clause.RTypes) != 0 {
			return false
		}
		for _, v := range clause.List {
			if v.Op() != ir.OLITERAL || !v.Type().IsString() || len(v.Init()) != 0 {
				return false
			}
		}
	}
	return true
}

func byteViewSource(conv *ir.ConvExpr) (ir.OwnershipByteView, bool) {
	v := ir.OwnershipByteView{Conv: conv, Source: conv.X}
	x := conv.X
	if conv.Op() != ir.OBYTES2STR || !conv.Type().IsString() || !x.Type().IsSlice() ||
		!types.Identical(x.Type().Elem(), types.Types[types.TUINT8]) || len(x.Init()) != 0 {
		return v, false
	}
	if idx, ok := x.(*ir.IndexExpr); ok {
		if idx.Op() != ir.OINDEX || !rowSlice(idx.X.Type()) || len(idx.Index.Init()) != 0 ||
			idx.Index.Op() != ir.ONAME && idx.Index.Op() != ir.OLITERAL {
			return v, false
		}
		v.Element = idx.Index
		x = idx.X
	} else if s, ok := x.(*ir.SliceExpr); ok {
		if s.Op() != ir.OSLICE && s.Op() != ir.OSLICE3 {
			return v, false
		}
		v.Low, v.High, v.Max = s.Low, s.High, s.Max
		for _, i := range []ir.Node{s.Low, s.High, s.Max} {
			if i != nil && (len(i.Init()) != 0 || i.Op() != ir.ONAME && i.Op() != ir.OLITERAL) {
				return v, false
			}
		}
		x = s.X
	}
	v.Base, _ = x.(*ir.Name)
	return v, v.Base != nil && (v.Base.Class == ir.PAUTO || v.Base.Class == ir.PPARAM) && !v.Base.IsClosureVar()
}

func (c *checker) byteView(use ir.Node, i int, conv *ir.ConvExpr) {
	v, ok := byteViewSource(conv)
	if !ok || !c.rowRead(v.Source) && c.borrow(v.Source).root == nil {
		reject(conv, "string view requires a live byte slice")
		return
	}
	c.recordByteView(v, use, i)
}

func (c *checker) recordByteView(v ir.OwnershipByteView, use ir.Node, i int) {
	v.Use, v.Index = use, i
	if call, ok := use.(*ir.CallExpr); ok {
		v.Target = directTarget(call)
	}
	pkg := typecheck.Target
	if pkg.OwnershipByteViews == nil {
		pkg.OwnershipByteViews = make(map[*ir.Func][]ir.OwnershipByteView)
	}
	pkg.OwnershipByteViews[c.fn] = append(pkg.OwnershipByteViews[c.fn], v)
}

func validByteView(fn *ir.Func, v ir.OwnershipByteView, summary ir.OwnershipSummary) bool {
	if v.Conv != nil && stringBytes(v.Conv) {
		return validStringBytes(fn, v, summary)
	}
	if v.Base == nil || v.Base.Curfn != fn || v.Conv == nil {
		return false
	}
	got, ok := byteViewSource(v.Conv)
	if !ok || got.Base != v.Base || got.Element != v.Element || got.Source != v.Source || got.Low != v.Low || got.High != v.High || got.Max != v.Max {
		return false
	}
	switch n := v.Use.(type) {
	case *ir.CallExpr:
		if v.Target == nil || directTarget(n) != v.Target || v.Index < 0 || v.Index >= len(n.Args) ||
			n.Args[v.Index] != v.Conv || !readsParam(summary.ReadOnly, v.Index) {
			return false
		}
		sig := v.Target.Type()
		return sig.Recv() == nil && sig.NumParams() == len(n.Args) && types.Identical(sig.Param(v.Index).Type, v.Conv.Type())
	case *ir.SwitchStmt:
		return v.Target == nil && v.Index == 0 && byteViewSwitch(n, v.Conv)
	case *ir.BinaryExpr:
		return v.Target == nil && byteViewComparison(n) &&
			(v.Index == 0 && n.X == v.Conv || v.Index == 1 && n.Y == v.Conv)
	}
	return false
}

// Recheck the final projections just before order splits slices into
// reusable temporaries. Each conversion must have exactly one use,
// in the original call, comparison or switch. Check the other
// operands only once per call, even for long argument lists.
func verifyByteViews(fn *ir.Func, views []ir.OwnershipByteView, summaries map[*ir.Func]ir.OwnershipSummary) *ir.ConvExpr {
	uses := make(map[ir.Node]int)
	for _, v := range views {
		uses[v.Use], uses[v.Conv] = 0, 0
	}
	// Hidden operands are uses too. A second reference through a
	// descriptor or initializer would outlive the certified operand.
	var count func(ir.Node) bool
	count = func(n ir.Node) bool {
		if _, ok := uses[n]; ok {
			uses[n]++
		}
		return ir.DoChildrenWithHidden(n, count)
	}
	for _, stmt := range fn.Body {
		count(stmt)
	}
	for _, v := range views {
		if count, ok := uses[v.Use]; ok {
			if count != 1 {
				return v.Conv
			}
			if call, ok := v.Use.(*ir.CallExpr); ok && !byteViewCall(call) {
				return v.Conv
			}
			delete(uses, v.Use)
		}
		if uses[v.Conv] != 1 || !validByteView(fn, v, summaries[v.Target]) {
			return v.Conv
		}
		delete(uses, v.Conv)
	}
	return nil
}

// LowerByteViews lets SSA construct temporary headers in either
// direction without allocating storage or copying the borrowed bytes.
func LowerByteViews(fn *ir.Func, views []ir.OwnershipByteView) bool {
	if bad := verifyByteViews(fn, views, typecheck.Target.OwnershipSummaries); bad != nil {
		reject(bad, "unverified string or byte slice loan")
		return false
	}
	for _, v := range views {
		if stringBytes(v.Conv) {
			v.Conv.SetOp(ir.OSTR2BYTESTMP)
		} else {
			v.Conv.SetOp(ir.OBYTES2STRTMP)
		}
	}
	return true
}
