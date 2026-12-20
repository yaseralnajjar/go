// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Prove borrowed results bottom up. A wrapper may forward a view, but
// two recursive functions cannot establish each other's provenance.
func recordViews(pkg *ir.Package, funcs []*ir.Func) {
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if fn.Sym().Linkname != "" {
				continue
			}
			// Instantiated bodies run the full checker in this package.
			// A shared body never relies on a particular caller's bounds.
			shape := shapeFunction(fn.Type()) && !fn.Wrapper() && fn.OClosure == nil && fn.Pragma&^ir.Noinline == 0
			if (concreteBody(fn) || shape) && stringViewSignature(fn.Type(), firstDataParam(fn)) && returnsStringView(fn) {
				saveSummary(pkg, fn, ir.OwnershipSummary{Result: stringViewResult})
				continue
			}
			if fn.Type().HasShape() || fn.Wrapper() && fn.Dupok() {
				if len(fn.Body) != 0 && fn.Pragma&^ir.Noinline == 0 {
					recordDynamicView(pkg, fn)
				}
				continue
			}
			if !concreteBody(fn) {
				continue
			}
			if fn.Pragma&^ir.Noinline == 0 && !recordView(pkg, fn) {
				recordDynamicView(pkg, fn)
			}
		}
	})
}

// A view borrows only its first data argument. Other parameters,
// including lifted callback captures, may borrow pointer-free storage
// for the duration of the call. Check overlaps at the call site.
func viewArgument(t *types.Type) bool {
	return copyValue(t) || view(t) || pointer(t)
}

// A view never owns its backing storage. Constant projections impose
// bounds on the caller. Dynamic projections must prove them in the body.
func viewSignature(fn *ir.Func, dynamic bool) bool {
	sig := fn.Type()
	i := firstDataParam(fn)
	if sig.Recv() != nil || sig.NumParams() <= i || sig.NumResults() == 0 || sig.IsVariadic() || fn.OClosure != nil {
		return false
	}
	if sig.NumResults() > 1 && (!dynamic || !sliceTupleType(sig)) {
		return false
	}
	if fn.Wrapper() {
		if !dynamic || !fn.Dupok() || sig.HasShape() || len(fn.Body) != 1 {
			return false
		}
		var call *ir.CallExpr
		if sig.NumResults() == 1 {
			call, _ = singleReturn(fn.Body[0]).(*ir.CallExpr)
		} else if ret, ok := fn.Body[0].(*ir.ReturnStmt); ok {
			call, _ = forwardTuple(fn, ret)
		}
		if call == nil || !viewAdapter(fn, call) {
			return false
		}
	} else if sig.HasShape() {
		if !dynamic || sig.Param(0).Sym == nil || sig.Param(0).Sym.Name != typecheck.LocalDictName {
			return false
		}
	} else if fn.Dupok() {
		return false
	}
	for _, f := range sig.Params()[i+1:] {
		if !dynamic || !viewArgument(f.Type) {
			return false
		}
	}
	p, r := sig.Param(i), sig.Result(0)
	return borrowFormal(p) && view(p.Type) && scalar(p.Type.Elem()) && r.Sym == nil && types.Identical(p.Type, r.Type)
}

// A generated adapter supplies its static dictionary and forwards
// every source argument in order to a checked instantiation.
func viewAdapter(fn *ir.Func, call *ir.CallExpr) bool {
	target := directTarget(call)
	if target == nil || !target.Type().HasShape() || len(call.Args) != fn.Type().NumParams()+1 ||
		len(call.Args) != target.Type().NumParams() || call.GoDefer || call.IsDDD ||
		!typecheck.Target.OwnershipSummaries[target].View.Dynamic ||
		!(&checker{fn: fn}).dictionaryArg(call, target, call.Args[0]) {
		return false
	}
	for i, p := range fn.Type().Params() {
		if p.Nname != call.Args[i+1] || !types.Identical(p.Type, target.Type().Param(i+1).Type) {
			return false
		}
	}
	return true
}

func validView(v ir.OwnershipView) bool {
	if v.Dynamic {
		return v.Low == 0 && v.High == 0 && v.Max == 0 &&
			(v.MaxTrim == 0 || v.BoundedTrim && 0 < v.MaxTrim && v.MaxTrim <= maxOwnedBytes)
	}
	if v.BoundedTrim || v.MaxTrim != 0 || v.Low < 0 || v.Low > maxOwnedBytes || v.High > maxOwnedBytes || v.Max > maxOwnedBytes {
		return false
	}
	if v.High == -1 {
		return v.Max == -1
	}
	return v.Low <= v.High && (v.Max == -1 || v.High <= v.Max)
}

func recordView(pkg *ir.Package, fn *ir.Func) bool {
	if !viewSignature(fn, false) || len(fn.Body) != 1 {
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

// A dynamic view may start anywhere in the incoming slice. Every
// return must project the original header, or supply nil. No local
// allocation or second argument can supply even an empty result.
// The ordinary body checker validates effects and the actual bounds.
func recordDynamicView(pkg *ir.Package, fn *ir.Func) {
	if !viewSignature(fn, true) || pkg.OwnershipSummaries[fn].Result != 0 {
		return
	}
	first, ok := fn.Type().Param(firstDataParam(fn)).Nname.(*ir.Name)
	if !ok || first == nil || first.Curfn != fn || first.Class != ir.PPARAM || first.Addrtaken() || ir.Reassigned(first) {
		return
	}
	seen := false
	v := ir.OwnershipView{Dynamic: true, BoundedTrim: fn.Type().NumResults() == 1}
	for _, stmt := range fn.Body {
		if ir.Any(stmt, func(n ir.Node) bool {
			switch n := n.(type) {
			case *ir.ReturnStmt:
				if !viewResults(fn, n, first, false) {
					return true
				}
				seen = true
				if v.BoundedTrim {
					if trim, ok := viewTrim(n.Results[0], first); ok {
						v.MaxTrim = max(v.MaxTrim, trim)
					} else {
						v.BoundedTrim, v.MaxTrim = false, 0
					}
				}
			case *ir.ClosureExpr, *ir.GoDeferStmt:
				return true
			}
			return false
		}) {
			return
		}
	}
	if !seen {
		return
	}
	saveSummary(pkg, fn, ir.OwnershipSummary{Result: viewResult, View: v})
}

// viewTrim bounds the total number of elements removed by a projection.
// Every return must refer to the unchanged input. Bounds safety is
// checked separately, including any third index that limits capacity.
func viewTrim(v ir.Node, first *ir.Name) (int64, bool) {
	if v == first {
		return 0, true
	}
	switch n := v.(type) {
	case *ir.SliceExpr:
		low := bound(n.Low, 0)
		if n.X != first || low < 0 || low > maxOwnedBytes {
			return 0, false
		}
		if n.High == nil {
			return low, true
		}
		tail := endOffset(n.High, first)
		if tail >= 0 && tail <= maxOwnedBytes-low {
			return low + tail, true
		}
	case *ir.CallExpr:
		if viewSource(n) == first {
			bounds := typecheck.Target.OwnershipSummaries[directTarget(n)].View
			return bounds.MaxTrim, bounds.BoundedTrim
		}
	}
	return 0, false
}

func viewOf(v ir.Node, first *ir.Name) bool {
	if len(v.Init()) != 0 {
		return false
	}
	if v == first || ir.IsNil(v) {
		return true
	}
	if call, ok := v.(*ir.CallExpr); ok {
		return viewSource(call) == first
	}
	s, ok := v.(*ir.SliceExpr)
	return ok && (s.Op() == ir.OSLICE || s.Op() == ir.OSLICE3) && s.X == first
}

func (c *checker) returnView(ret *ir.ReturnStmt, v ir.Node) {
	first := c.fn.Type().Param(firstDataParam(c.fn)).Nname.(*ir.Name)
	if !viewOf(v, first) {
		reject(v, "returned view must borrow the first argument")
		return
	}
	if ir.IsNil(v) {
		return
	}
	if call, ok := v.(*ir.CallExpr); ok {
		c.bindView(call, ir.OwnershipViewCall{Source: first, Return: ret})
		return
	}
	if c.borrow(v).root != first {
		reject(v, "returned view lost its source")
	}
	if s, ok := v.(*ir.SliceExpr); ok && !s.Bounded() {
		reject(v, "cannot return a slice borrow without proven bounds")
	}
}

func viewSource(call *ir.CallExpr) *ir.Name {
	fn := directTarget(call)
	if fn == nil || len(call.Init()) != 0 || typecheck.Target.OwnershipSummaries[fn].Result != viewResult {
		return nil
	}
	i := firstDataParam(fn)
	if len(call.Args) <= i || len(call.Args) != fn.Type().NumParams() {
		return nil
	}
	x, _ := call.Args[i].(*ir.Name)
	return x
}

func (c *checker) bindView(call *ir.CallExpr, proof ir.OwnershipViewCall) ir.OwnershipView {
	c.checkedCall(call, false)
	return c.recordViewCall(call, proof)
}

func (c *checker) recordViewCall(call *ir.CallExpr, proof ir.OwnershipViewCall) ir.OwnershipView {
	pkg := typecheck.Target
	proof.Caller, proof.Callee = c.fn, directTarget(call)
	proof.Bounds = pkg.OwnershipSummaries[proof.Callee].View
	if pkg.OwnershipViews == nil {
		pkg.OwnershipViews = make(map[*ir.CallExpr]ir.OwnershipViewCall)
	}
	pkg.OwnershipViews[call] = proof
	return proof.Bounds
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
	if v.Dynamic {
		if !v.BoundedTrim {
			return l.unknown(), extent{}
		}
		// The result may have been capped at its length. A nonzero
		// trim can also change its origin, even if every return
		// removes exactly the same number of elements.
		length := max(0, e.length-v.MaxTrim)
		if v.MaxTrim != 0 {
			l = l.unknown()
		}
		return l, extent{length, length}
	}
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

func (a *fixedAudit) validViewCall(proof ir.OwnershipViewCall, fn *ir.Func, call *ir.CallExpr, parent ir.Node) bool {
	if proof.Caller != fn || proof.Callee == nil || directTarget(call) != proof.Callee ||
		proof.Source == nil || proof.Source.Curfn != fn || viewSource(call) != proof.Source ||
		typecheck.Target.OwnershipSummaries[proof.Callee].View != proof.Bounds {
		return false
	}
	if proof.Callee.Type().HasShape() && !(&checker{fn: fn}).dictionaryArg(call, proof.Callee, call.Args[0]) {
		return false
	}
	if proof.Callee.Type().NumResults() > 1 {
		if ret := proof.Return; ret != nil {
			forward, inner := forwardTuple(fn, ret)
			return ret == a.returning && parent == inner && forward == call && proof.Tuple == nil &&
				proof.Def == nil && proof.Destination == nil && proof.Outputs == [2]*ir.Name{} &&
				typecheck.Target.OwnershipSummaries[fn].View.Dynamic && fn.Type().Param(firstDataParam(fn)).Nname == proof.Source
		}
		return a.validViewTuple(proof, call, parent)
	}
	if proof.Tuple != nil {
		return false
	}
	if ret := proof.Return; ret != nil {
		return proof.Def == nil && proof.Destination == nil && parent == ret && len(ret.Results) == 1 &&
			ret.Results[0] == call && typecheck.Target.OwnershipSummaries[fn].View.Dynamic &&
			fn.Type().Param(firstDataParam(fn)).Nname == proof.Source
	}
	return proof.Def != nil && parent == proof.Def && proof.Def.Y == call && proof.Destination != nil &&
		proof.Def.X == proof.Destination && proof.Destination.Defn == proof.Def && proof.Destination.Curfn == fn
}

// Re-establish the source on the final IR after escape analysis.
// No call-site proof can rescue a projection of a different allocation
// or a header that was replaced after entry.
func validDynamicView(fn *ir.Func, v ir.OwnershipView) bool {
	if !v.Dynamic || !validView(v) || !viewSignature(fn, true) || v.BoundedTrim && fn.Type().NumResults() != 1 {
		return false
	}
	first, ok := fn.Type().Param(firstDataParam(fn)).Nname.(*ir.Name)
	if !ok || first == nil || first.Class != ir.PPARAM || first.Curfn != fn || first.Addrtaken() {
		return false
	}
	seen := false
	for _, stmt := range fn.Body {
		if ir.Any(stmt, func(n ir.Node) bool {
			switch n := n.(type) {
			case *ir.ReturnStmt:
				seen = true
				if !viewResults(fn, n, first, true) {
					return true
				}
				if v.BoundedTrim {
					trim, ok := viewTrim(n.Results[0], first)
					return !ok || trim > v.MaxTrim
				}
			case *ir.AddrExpr:
				return n.X == first
			case *ir.ClosureExpr, *ir.GoDeferStmt:
				return true
			}
			return writesIndex(n, first, nil)
		}) {
			return false
		}
	}
	return seen
}

// After verifying the call and its dictionary, replace a pure capacity
// clamp with its one slice expression. The summary alone cannot authorize
// this rewrite: a length-preserving function can still have side effects.
func lowerViewClips(fn *ir.Func) {
	ir.VisitList(fn.Body, func(n ir.Node) {
		as, ok := n.(*ir.AssignStmt)
		if !ok || !as.Def {
			return
		}
		call, ok := as.Y.(*ir.CallExpr)
		if !ok || call.Type() == nil || !call.Type().IsSlice() || call.GoDefer || call.IsDDD || call.NoInline || len(call.KeepAlive) != 0 || call.RType != nil {
			return
		}
		x := viewSource(call)
		if x == nil || len(x.Init()) != 0 || !types.Identical(x.Type(), call.Type()) {
			return
		}
		target := directTarget(call)
		v := typecheck.Target.OwnershipSummaries[target].View
		if target.Pragma&ir.Noinline != 0 || len(target.Body) != 1 || len(call.Args) != firstDataParam(target)+1 ||
			!v.BoundedTrim || v.MaxTrim != 0 {
			return
		}
		p, ok := target.Type().Param(firstDataParam(target)).Nname.(*ir.Name)
		if !ok || p == nil || !clipsToLength(singleReturn(target.Body[0]), p) {
			return
		}
		ir.WithFunc(fn, func() {
			pos := call.Pos()
			length := func() ir.Node { return typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, x)) }
			s := ir.NewSliceExpr(pos, ir.OSLICE3, x, nil, length(), length())
			s.SetBounded(true)
			as.Y = typecheck.Expr(s)
		})
	})
}
