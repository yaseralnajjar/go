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
	for _, a := range call.Args {
		if len(a.Init()) != 0 {
			return false
		}
		switch a.Op() {
		case ir.ONAME, ir.OLITERAL:
			if !copyValue(a.Type()) {
				return false
			}
		case ir.OBYTES2STR:
			if _, ok := byteViewSource(a.(*ir.ConvExpr)); !ok {
				return false
			}
		default:
			return false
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
	if s, ok := x.(*ir.SliceExpr); ok {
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

func (c *checker) byteView(call *ir.CallExpr, i int, conv *ir.ConvExpr) {
	v, ok := byteViewSource(conv)
	if !ok || c.borrow(v.Source).root == nil {
		reject(conv, "string view requires a live byte slice")
		return
	}
	v.Call, v.Target, v.Index = call, directTarget(call), i
	pkg := typecheck.Target
	if pkg.OwnershipByteViews == nil {
		pkg.OwnershipByteViews = make(map[*ir.Func][]ir.OwnershipByteView)
	}
	pkg.OwnershipByteViews[c.fn] = append(pkg.OwnershipByteViews[c.fn], v)
}

func validByteView(fn *ir.Func, v ir.OwnershipByteView, summary ir.OwnershipSummary) bool {
	call := v.Call
	if v.Base == nil || v.Base.Curfn != fn || v.Target == nil || directTarget(call) != v.Target || v.Index < 0 || v.Index >= len(call.Args) ||
		call.Args[v.Index] != v.Conv || !readsParam(summary.ReadOnly, v.Index) {
		return false
	}
	sig := v.Target.Type()
	if sig.Recv() != nil || sig.NumParams() != len(call.Args) || !types.Identical(sig.Param(v.Index).Type, v.Conv.Type()) {
		return false
	}
	got, ok := byteViewSource(v.Conv)
	return ok && got.Base == v.Base && got.Source == v.Source && got.Low == v.Low && got.High == v.High && got.Max == v.Max
}

// Recheck the final projections just before order splits slices into
// reusable temporaries. Each conversion must have exactly one use,
// as an immediate argument of the original call. Check the other
// operands only once per call, even for long argument lists.
func verifyByteViews(fn *ir.Func, views []ir.OwnershipByteView, summaries map[*ir.Func]ir.OwnershipSummary) *ir.ConvExpr {
	uses := make(map[ir.Node]int)
	for _, v := range views {
		uses[v.Call], uses[v.Conv] = 0, 0
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		if _, ok := uses[n]; ok {
			uses[n]++
		}
	})
	for _, v := range views {
		if count, ok := uses[v.Call]; ok {
			if count != 1 || !byteViewCall(v.Call) {
				return v.Conv
			}
			delete(uses, v.Call)
		}
		if uses[v.Conv] != 1 || !validByteView(fn, v, summaries[v.Target]) {
			return v.Conv
		}
		delete(uses, v.Conv)
	}
	return nil
}

// LowerByteViews lets SSA construct the temporary string header
// without allocating storage or copying the borrowed bytes.
func LowerByteViews(fn *ir.Func, views []ir.OwnershipByteView) bool {
	if bad := verifyByteViews(fn, views, typecheck.Target.OwnershipSummaries); bad != nil {
		reject(bad, "unverified byte slice loan to string parameter")
		return false
	}
	for _, v := range views {
		v.Conv.SetOp(ir.OBYTES2STRTMP)
	}
	return true
}
