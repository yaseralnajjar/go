// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A returned view is a projection of the caller's backing storage. The
// only accepted producer is a direct function with a single return of
// its slice parameter, optionally sliced at constant bounds.
func viewSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.NumParams() != 1 || sig.NumResults() != 1 || sig.IsVariadic() ||
		sig.HasShape() || fn.Dupok() || fn.Wrapper() || fn.OClosure != nil {
		return false
	}
	p, r := sig.Param(0), sig.Result(0)
	return borrowFormal(p) && view(p.Type) && scalar(p.Type.Elem()) && r.Sym == nil && types.Identical(p.Type, r.Type)
}

func validView(v ir.OwnershipView) bool {
	if v.Low < 0 || v.Low > maxOwnedBytes || v.High > maxOwnedBytes || v.Max > maxOwnedBytes {
		return false
	}
	if v.High == -1 {
		return v.Max == -1
	}
	return v.Low <= v.High && (v.Max == -1 || v.High <= v.Max)
}

func recordView(pkg *ir.Package, fn *ir.Func) bool {
	if !viewSignature(fn) || len(fn.Body) != 1 {
		return false
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 || len(ret.Results[0].Init()) != 0 {
		return false
	}
	x := ret.Results[0]
	v := ir.OwnershipView{High: -1, Max: -1}
	slice, ok := x.(*ir.SliceExpr)
	if ok {
		if slice.Op() != ir.OSLICE && slice.Op() != ir.OSLICE3 {
			return false
		}
		v.Low = bound(slice.Low, 0)
		v.High = bound(slice.High, -1)
		v.Max = bound(slice.Max, -1)
		if slice.High != nil && v.High < 0 || slice.Max != nil && v.Max < 0 || !validView(v) {
			return false
		}
		x = slice.X
	}
	if x != fn.Type().Param(0).Nname || len(x.Init()) != 0 {
		return false
	}
	// The checked link admits no outside callers. checkViewCall
	// discharges the callee's bounds obligation at every direct call.
	if slice != nil {
		slice.SetBounded(true)
	}
	saveSummary(pkg, fn, ir.OwnershipSummary{Result: viewResult, View: v})
	return true
}

func viewSource(call *ir.CallExpr) *ir.Name {
	fn := directTarget(call)
	if fn == nil || len(call.Args) != 1 || len(call.Init()) != 0 || typecheck.Target.OwnershipSummaries[fn].Result != viewResult {
		return nil
	}
	x, _ := call.Args[0].(*ir.Name)
	return x
}

// With an omitted high index, low must be within len. Otherwise
// cap is the bound, including when a full slice specifies a maximum.
func (c *checker) checkViewCall(call *ir.CallExpr, v ir.OwnershipView) {
	x := viewSource(call)
	if x == nil || c.live[x] == 0 && c.borrowRoots[x] == nil {
		reject(call, "returned slice view requires a named live source")
		return
	}
	e := c.extents[x]
	if v.High < 0 && v.Low > e.length || max(v.High, v.Max) > e.capacity {
		reject(call, "cannot prove bounds of returned slice view")
	}
}

func projectView(l loan, e extent, v ir.OwnershipView) (loan, extent) {
	width := l.root.Type().Elem().Size()
	limit := (l.hi - l.lo) / width
	if v.Max >= 0 {
		limit = v.Max
		e.capacity = v.Max
	}
	if v.High >= 0 {
		e.length = v.High
	}
	return l.elements(v.Low, limit, width), extent{e.length - v.Low, e.capacity - v.Low}
}

func validViewCall(proof ir.OwnershipViewCall, fn *ir.Func, call *ir.CallExpr, parent ir.Node) bool {
	return proof.Caller == fn && parent == proof.Def && proof.Def.Y == call &&
		proof.Def.X == proof.Destination && proof.Destination.Defn == proof.Def &&
		proof.Destination.Curfn == fn && proof.Source.Curfn == fn &&
		directTarget(call) == proof.Callee && viewSource(call) == proof.Source &&
		typecheck.Target.OwnershipSummaries[proof.Callee].View == proof.Bounds
}
