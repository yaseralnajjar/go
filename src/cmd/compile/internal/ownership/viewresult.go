// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"slices"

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
			ir.WithFunc(fn, func() {
				lowerCompactions(fn)
				bindMixedResults(fn)
				splitViewBindings(fn)
				bindViewWindows(fn)
			})
			// Instantiated bodies run the full checker in this package.
			// A shared body never relies on a particular caller's bounds.
			shape := shapeFunction(fn.Type()) && !fn.Wrapper() && fn.OClosure == nil && fn.Pragma&^ir.Noinline == 0
			if concreteBody(fn) || shape {
				if i := stringViewSource(fn); i >= 0 {
					saveSummary(pkg, fn, ir.OwnershipSummary{Result: stringViewResult, View: ir.OwnershipView{Source: i}})
					continue
				}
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

// Name each owner or intermediate borrow supplying a view in the
// order in which its calls execute. The lifetime graph can then
// follow a chain such as trim(normalize(input)) to the allocation.
// For a window expression, keep the existing restrictions on bounds
// evaluation. Only a direct call can move ahead of later calls.
func bindViewWindows(fn *ir.Func) {
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		var call *ir.CallExpr
		var tuple *ir.AssignListStmt
		var declaration bool
		switch as := stmt.(type) {
		case *ir.AssignStmt:
			dst, ok := as.X.(*ir.Name)
			if !ok || dst.Curfn != fn || dst.IsClosureVar() || dst.Addrtaken() {
				return nil
			}
			if as.Def {
				if dst.Defn != as || !recordDecl(as, dst) {
					return nil
				}
				declaration = true
			} else if len(as.Init()) != 0 || dst.Class != ir.PPARAMOUT && dst.Class != ir.PAUTO {
				return nil
			}
			call, _ = as.Y.(*ir.CallExpr)
		case *ir.AssignListStmt:
			if !as.Def || len(as.Rhs) < 2 {
				return nil
			}
			tuple = as
			call = resultInvocation(as.Rhs)
		case *ir.ReturnStmt:
			if len(as.Init()) != 0 || len(as.Results) != 1 {
				return nil
			}
			call, _ = as.Results[0].(*ir.CallExpr)
		}
		if call == nil {
			return nil
		}
		target := directTarget(call)
		if target == nil {
			return nil
		}
		if tuple != nil {
			inner := resultCallInit(tuple.Rhs[0])
			if _, ok := assignmentDecls(fn, tuple); !ok || inner == nil || !verifiedAssignmentTemps(fn, target.Type(), inner, tuple) {
				return nil
			}
		}
		var slots []*ir.Node
		for {
			slot := viewOperand(fn, call)
			if slot == nil {
				break
			}
			if window, ok := (*slot).(*ir.SliceExpr); ok {
				if stageWindow(fn, call, window, (declaration || tuple != nil) && len(slots) == 0) {
					slots = append(slots, slot)
				}
				break
			}
			inner, ok := (*slot).(*ir.CallExpr)
			if !ok || !inner.Type().IsString() || directTarget(inner) == nil || len(inner.Init()) != 0 || inner.GoDefer || inner.DeferAt != nil {
				break
			}
			slots = append(slots, slot)
			call = inner
		}
		if len(slots) == 0 {
			return nil
		}
		slices.Reverse(slots)
		return append(stageSlots(fn, slots, nil), stmt)
	})
}

// String bounds must stay after any other argument calls. Stage
// only a sole data argument. Slice views use their original direct
// declaration context, with the bounds proof checked on the new slot.
func stageWindow(fn *ir.Func, call *ir.CallExpr, window *ir.SliceExpr, direct bool) bool {
	src, ok := window.X.(*ir.Name)
	if !ok || src.Curfn != fn || len(window.Init()) != 0 {
		return false
	}
	switch window.Op() {
	case ir.OSLICESTR:
		return len(call.Args) == firstDataParam(directTarget(call))+1
	case ir.OSLICE, ir.OSLICE3:
		return direct && view(src.Type())
	}
	return false
}

// A verified dictionary may precede the first data operand. No call,
// receive or access through an indirect callee can precede it.
func viewOperand(fn *ir.Func, call *ir.CallExpr) *ir.Node {
	if call.GoDefer || call.DeferAt != nil || call.IsDDD || call.Op() != ir.OCALLFUNC || len(call.Fun.Init()) != 0 {
		return nil
	}
	source := stringViewInput(call)
	if source == nil {
		source = viewInput(call, viewResult)
	}
	if source == nil {
		return nil
	}
	target := directTarget(call)
	i := firstDataParam(target)
	if call.Fun != target.Nname || call.Args[i] != source || i != 0 && !(&checker{fn: fn}).dictionaryArg(call, target, call.Args[0]) {
		return nil
	}
	return &call.Args[i]
}

// A view borrows one inferred argument. Other parameters,
// including lifted callback captures, may borrow pointer-free storage
// for the duration of the call. Check overlaps at the call site.
func viewArgument(t *types.Type) bool {
	return copyValue(t) || view(t) || pointer(t)
}

// A view never owns its backing storage. Constant projections impose
// bounds on the caller. Dynamic projections must prove them in the body.
func viewSignature(fn *ir.Func, v ir.OwnershipView) bool {
	return viewSignatureFor(fn, v, viewOutput(fn))
}

func viewSignatureFor(fn *ir.Func, v ir.OwnershipView, result *types.Type) bool {
	dynamic := v.Dynamic
	sig := fn.Type()
	i := firstDataParam(fn)
	if !validInterval(fn, v) || sig.Recv() != nil || v.Source < i || v.Source >= sig.NumParams() || sig.NumResults() == 0 || sig.IsVariadic() || fn.OClosure != nil {
		return false
	}
	if sig.NumResults() > 1 && !dynamic {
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
	for j, f := range sig.Params()[i:] {
		if i+j != v.Source && (!dynamic || !viewArgument(f.Type)) {
			return false
		}
	}
	p := sig.Param(v.Source)
	return borrowFormal(p) && view(p.Type) && scalar(p.Type.Elem()) && result != nil && types.Identical(p.Type, result)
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
		return v.Source >= 0 && v.Low == 0 && v.High == 0 && v.Max == 0 &&
			(v.MaxTrim == 0 || v.BoundedTrim && 0 < v.MaxTrim && v.MaxTrim <= maxOwnedBytes)
	}
	if v.Source != 0 || v.BoundedTrim || v.MaxTrim != 0 || v.Low < 0 || v.Low > maxOwnedBytes || v.High > maxOwnedBytes || v.Max > maxOwnedBytes {
		return false
	}
	if v.High == -1 {
		return v.Max == -1
	}
	return v.Low <= v.High && (v.Max == -1 || v.High <= v.Max)
}

func recordView(pkg *ir.Package, fn *ir.Func) bool {
	if !viewSignature(fn, ir.OwnershipView{}) || len(fn.Body) != 1 {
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

// All projections of a call, across branches and tuple positions,
// must identify a single parameter. A nil slice contributes no root.
type viewOrigins struct{ root *ir.Name }

func (o *viewOrigins) add(x *ir.Name) bool {
	if o.root == nil {
		o.root = x
	}
	return x == nil || x == o.root
}

// Identify the incoming storage before checking how the header changes.
// For an all-nil result retain the conservative first-input contract.
func (o viewOrigins) parameter(fn *ir.Func) (int, *ir.Name) {
	for i := firstDataParam(fn); i < fn.Type().NumParams(); i++ {
		x, _ := fn.Type().Param(i).Nname.(*ir.Name)
		if o.root != nil && o.root != x {
			continue
		}
		if x != nil && x.Class == ir.PPARAM && x.Curfn == fn && !x.Addrtaken() {
			return i, x
		}
		break
	}
	return -1, nil
}

// A borrowed header can change without changing its backing storage.
// The ordinary cursor checker proves each step on every incoming edge.
// The post-escape audit also requires the resulting bounds certificate.
func viewCursorStep(n ir.Node, x *ir.Name) *ir.SliceExpr {
	as, ok := n.(*ir.AssignStmt)
	if !ok || !view(x.Type()) {
		return nil
	}
	if _, valid := cursorUpdate(as, x); !valid {
		return nil
	}
	return as.Y.(*ir.SliceExpr)
}

// A cursor keeps its initial storage even though no particular offset
// survives. Reject every other write, including a tuple or range target.
// After escape analysis the cursor audit also checks the exact steps.
func preservesStorage(x *ir.Name, lowered bool) bool {
	if !cursorHeader(x) || x.Curfn == nil {
		return false
	}
	return !anyWithHidden(x.Curfn, func(n ir.Node) bool {
		if n == x.Defn && x.Class == ir.PAUTO || !writesIndex(n, x, nil) {
			return false
		}
		step := viewCursorStep(n, x)
		return step == nil || lowered && !step.Bounded()
	})
}

// Infer one source parameter across all non-nil results, including
// forwarded tuples. A nil result contributes no origin and erases any
// lower bound on length. No call site can choose among multiple roots.
func recordDynamicView(pkg *ir.Package, fn *ir.Func) {
	sig := fn.Type()
	if viewOutput(fn) == nil || pkg.OwnershipSummaries[fn].Result != 0 || !explicitViewResults(fn) {
		return
	}
	var origins viewOrigins
	seen := false
	v := ir.OwnershipView{Dynamic: true, BoundedTrim: sig.NumResults() == 1}
	for _, stmt := range fn.Body {
		if anyWithHidden(stmt, func(n ir.Node) bool {
			switch n := n.(type) {
			case *ir.ReturnStmt:
				x, ok := viewResults(fn, n, nil)
				if !ok || !origins.add(x) {
					return true
				}
				seen = true
				if v.BoundedTrim {
					if trim, ok := viewTrim(n.Results[0], x); ok {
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
	i, source := origins.parameter(fn)
	v.Source = i
	if !viewSignature(fn, v) {
		return
	}
	if !pkg.OwnershipSummaries[fn].ErrorResult {
		v.Window = inferInterval(fn, source, v)
	}
	if ir.Reassigned(source) {
		if !preservesStorage(source, false) {
			return
		}
		// A loop may consume the entire input. Even a direct return
		// of the parameter no longer promises its original length.
		v.BoundedTrim, v.MaxTrim = false, 0
	}
	fact := pkg.OwnershipSummaries[fn]
	fact.Result, fact.View = viewResult, v
	saveSummary(pkg, fn, fact)
}

// viewTrim bounds the total number of elements removed by a projection.
// Every return must refer to the unchanged input. Bounds safety is
// checked separately, including any third index that limits capacity.
func viewTrim(v ir.Node, source *ir.Name) (int64, bool) {
	if source == nil {
		return 0, false
	}
	// viewResults has established a single, stable path. Sum the
	// losses along that path. A tuple has no per-result length proof.
	var total int64
	writes := indexOracle(source.Curfn)
	for v != source {
		switch n := v.(type) {
		case *ir.Name:
			def, ok := n.Defn.(*ir.AssignStmt)
			if !ok || writes().Reassigned(n) {
				return 0, false
			}
			v = def.Y
		case *ir.SliceExpr:
			x, ok := n.X.(*ir.Name)
			low := bound(n.Low, 0)
			if !ok || low < 0 || low > maxOwnedBytes-total {
				return 0, false
			}
			total += low
			if n.High != nil {
				tail := endOffset(n.High, x)
				if tail < 0 || tail > maxOwnedBytes-total {
					return 0, false
				}
				total += tail
			}
			v = x
		case *ir.CallExpr:
			bounds := typecheck.Target.OwnershipSummaries[directTarget(n)].View
			if !bounds.BoundedTrim || bounds.MaxTrim > maxOwnedBytes-total {
				return 0, false
			}
			total += bounds.MaxTrim
			v = viewInput(n, viewResult)
		default:
			return 0, false
		}
	}
	return total, true
}

// A nil slice is the only valid projection with no backing source.
func (defs viewDefinitions) origin(fn *ir.Func, v ir.Node) (*ir.Name, bool) {
	if len(v.Init()) != 0 {
		return nil, false
	}
	if ir.IsNil(v) {
		return nil, true
	}
	switch n := v.(type) {
	case *ir.CallExpr:
		if v.Type().IsString() {
			v = stringViewInput(n)
		} else {
			x, window := returnViewInput(n)
			if window != nil && defs != nil && !window.Bounded() {
				return nil, false
			}
			v = x
		}
	case *ir.SliceExpr:
		if n.Op() != ir.OSLICE && n.Op() != ir.OSLICE3 && n.Op() != ir.OSLICESTR {
			return nil, false
		}
		v = n.X
	}
	x, _ := v.(*ir.Name)
	root := defs.source(fn, x)
	return root, root != nil
}

func viewParameter(fn *ir.Func) *ir.Name {
	v := typecheck.Target.OwnershipSummaries[fn].View
	x, _ := fn.Type().Param(v.Source).Nname.(*ir.Name)
	return x
}

func returnsBorrowedViews(fn *ir.Func) bool {
	fact := typecheck.Target.OwnershipSummaries[fn]
	return fact.Result == viewResult && fact.View.Dynamic || fact.Result == stringViewResult
}

// Error lowering appends two static strings to the data results. Only
// a string in the original data prefix can borrow from the caller.
func returnedTextView(fn *ir.Func, i int) bool {
	if typecheck.Target.OwnershipSummaries[fn].Result != stringViewResult {
		return false
	}
	fields := stringViewFields(fn)
	return i < len(fields) && fields[i].Type.IsString()
}

// Only the header itself can be read after the frame releases its
// owners. validViewReturns independently follows every definition
// to the inferred input, including any computed return operands.
func borrowedResultHeader(fn *ir.Func, i int, v ir.Node) bool {
	if fn == nil || len(v.Init()) != 0 || !v.Type().IsString() && !v.Type().IsSlice() {
		return false
	}
	if v.Type().IsString() {
		if !returnedTextView(fn, i) {
			return false
		}
		if emptyView(v) {
			return true
		}
		x, ok := v.(*ir.Name)
		return ok && x.Curfn == fn && !x.Addrtaken() && !x.IsClosureVar() && stableViewSource(fn, x) == viewParameter(fn)
	}
	if !returnsBorrowedViews(fn) {
		return false
	}
	if ir.IsNil(v) {
		return true
	}
	x, ok := v.(*ir.Name)
	return ok && x.Curfn == fn && !x.Addrtaken() && !x.IsClosureVar() && returnedView(x)
}

// Give computed views a lexical definition before checking loans.
// Stage calls in Go evaluation order, leaving ordinary scalar reads
// together in the parallel assignment before cleanup. A forwarded
// call already has a single evaluation point for all its results.
func bindReturnViews(fn *ir.Func) {
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		ret, ok := stmt.(*ir.ReturnStmt)
		if !ok || len(ret.Init()) != 0 {
			return nil
		}
		if call, _ := forwardTuple(fn, ret); call != nil {
			as := ir.NewAssignListStmt(ret.Pos(), ir.OAS2, nil, ret.Results)
			as.Def = true
			for _, r := range fn.Type().Results() {
				as.Lhs.Append(declareOwnerSlot(fn, as, r.Type))
			}
			ret.Results = slices.Clone(as.Lhs)
			return ir.Nodes{typecheck.Stmt(as), ret}
		}
		var order operandOrder
		last := 0
		for i, v := range ret.Results {
			text := v.Type().IsString() && returnedTextView(fn, i)
			if !v.Type().IsSlice() && !text {
				if !order.collect(&ret.Results[i]) {
					break
				}
				continue
			}
			if ir.IsNil(v) || v.Op() == ir.ONAME || text && emptyView(v) {
				continue
			}
			order.early = append(order.early, &ret.Results[i])
			last = len(order.early)
		}
		if last == 0 {
			return nil
		}
		return append(stageSlots(fn, order.early[:last], nil), ret)
	})
}

// A returned header can extend a loan only into storage borrowed
// from this caller. Check the immediate use independently of liveness.
func returnedView(n ir.Node) bool {
	x, ok := n.(*ir.Name)
	if !ok {
		x = frameViewRoot(n)
	}
	if x == nil || x.Curfn == nil {
		return false
	}
	fn := x.Curfn
	return returnsBorrowedViews(fn) && stableViewSource(fn, x) == viewParameter(fn)
}

func (c *checker) returnView(ret *ir.ReturnStmt, v ir.Node) {
	source := viewParameter(c.fn)
	if x, ok := viewDefinitions(nil).origin(c.fn, v); !ok || source == nil || x != nil && x != source {
		reject(v, "returned view must borrow the inferred parameter")
		return
	}
	if ir.IsNil(v) {
		return
	}
	if call, ok := v.(*ir.CallExpr); ok {
		x, window := returnViewInput(call)
		c.bindView(call, ir.OwnershipViewCall{Source: x, Return: ret})
		if window != nil && !window.Bounded() {
			reject(window, "cannot return a slice borrow without proven bounds")
		}
		return
	}
	if c.borrow(v).root != source {
		reject(v, "returned view lost its source")
	}
	if s, ok := v.(*ir.SliceExpr); ok && !s.Bounded() {
		reject(v, "cannot return a slice borrow without proven bounds")
	}
}

// The index refers to the final signature, after specialization.
func viewInput(call *ir.CallExpr, result uint64) ir.Node {
	fn := directTarget(call)
	if fn == nil || len(call.Init()) != 0 || len(call.Args) != fn.Type().NumParams() {
		return nil
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	i := fact.View.Source
	if fact.Result != result || i < firstDataParam(fn) || i >= len(call.Args) {
		return nil
	}
	return call.Args[i]
}

func viewSource(call *ir.CallExpr) *ir.Name {
	x, _ := viewInput(call, viewResult).(*ir.Name)
	return x
}

// A returned call may project its input again. Only a dynamic callee
// proves its own bounds, independent of the incoming window size.
// Keep the window as a call operand so evaluation order and the usual
// argument overlap checks still apply.
func returnViewInput(call *ir.CallExpr) (*ir.Name, *ir.SliceExpr) {
	input := viewInput(call, viewResult)
	if x, ok := input.(*ir.Name); ok {
		return x, nil
	}
	window, ok := input.(*ir.SliceExpr)
	if !ok || window.Op() != ir.OSLICE && window.Op() != ir.OSLICE3 || len(window.Init()) != 0 {
		return nil, nil
	}
	fn := directTarget(call)
	if fn.Type().NumResults() != 1 || !typecheck.Target.OwnershipSummaries[fn].View.Dynamic {
		return nil, nil
	}
	x, _ := window.X.(*ir.Name)
	return x, window
}

func (c *checker) bindView(call *ir.CallExpr, proof ir.OwnershipViewCall) ir.OwnershipView {
	c.checkedCall(call, false)
	return c.recordViewCall(call, proof)
}

func (c *checker) recordViewCall(call *ir.CallExpr, proof ir.OwnershipViewCall) ir.OwnershipView {
	pkg := typecheck.Target
	proof.Caller, proof.Callee = c.fn, directTarget(call)
	proof.Bounds = pkg.OwnershipSummaries[proof.Callee].View
	if proof.Bounds.Window != [2]int{} {
		proof.Interval = c.contractCalls[call].window
	}
	if pkg.OwnershipViews == nil {
		pkg.OwnershipViews = make(map[*ir.CallExpr]ir.OwnershipViewCall)
	}
	pkg.OwnershipViews[call] = proof
	return proof.Bounds
}

// With an omitted high index, low must be within len. Otherwise
// cap is the bound, including when a full slice specifies a maximum.
func (c *checker) checkViewCall(call *ir.CallExpr, v ir.OwnershipView) {
	x, window := returnViewInput(call)
	if window != nil && (x == nil || !returnedView(x)) {
		reject(call, "returned slice window requires a stable borrowed parameter")
		return
	}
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
		proof.Source == nil || proof.Source.Curfn != fn ||
		typecheck.Target.OwnershipSummaries[proof.Callee].View != proof.Bounds {
		return false
	}
	x, window := returnViewInput(call)
	if x != proof.Source || window != nil && (proof.Return == nil || !window.Bounded()) {
		return false
	}
	if v := proof.Bounds; v.Window != [2]int{} && !matchesInterval(proof.Callee, v, call.Args, proof.Interval) {
		return false
	}
	if proof.Callee.Type().HasShape() && !(&checker{fn: fn}).dictionaryArg(call, proof.Callee, call.Args[0]) {
		return false
	}
	if proof.Callee.Type().NumResults() > 1 {
		if ret := proof.Return; ret != nil {
			forward, inner := forwardTuple(fn, ret)
			return ret == a.returning && parent == inner && forward == call && proof.Tuple == nil &&
				proof.Def == nil && proof.Destination == nil && proof.Outputs == nil &&
				typecheck.Target.OwnershipSummaries[fn].View.Dynamic && viewParameter(fn) == stableViewSource(fn, proof.Source)
		}
		return a.validViewTuple(proof, call, parent)
	}
	if proof.Tuple != nil {
		return false
	}
	if ret := proof.Return; ret != nil {
		return proof.Def == nil && proof.Destination == nil && parent == ret && len(ret.Results) == fn.Type().NumResults() &&
			slices.Contains(ret.Results, ir.Node(call)) && typecheck.Target.OwnershipSummaries[fn].View.Dynamic &&
			viewParameter(fn) == stableViewSource(fn, proof.Source)
	}
	return proof.Def != nil && parent == proof.Def && proof.Def.Y == call && proof.Destination != nil &&
		proof.Def.X == proof.Destination && proof.Destination.Defn == proof.Def && proof.Destination.Curfn == fn
}

// Re-establish the source on the final IR after escape analysis.
// No call-site proof can rescue a projection of a different allocation
// or an unchecked change of the source header.
func validDynamicView(fn *ir.Func, v ir.OwnershipView) bool {
	if !v.Dynamic || !validView(v) || !viewSignature(fn, v) || !explicitViewResults(fn) || v.BoundedTrim && fn.Type().NumResults() != 1 {
		return false
	}
	return validViewReturns(fn, v)
}

// Check the lowered definitions of both slices and strings. A split
// result can carry a borrow only in its original tuple position.
func validViewReturns(fn *ir.Func, v ir.OwnershipView) bool {
	source, ok := fn.Type().Param(v.Source).Nname.(*ir.Name)
	if !ok || source == nil || source.Class != ir.PPARAM || source.Curfn != fn || source.Addrtaken() {
		return false
	}
	defs := make(viewDefinitions)
	seen := false
	for _, stmt := range fn.Body {
		if anyWithHidden(stmt, func(n ir.Node) bool {
			switch n := n.(type) {
			case *ir.AssignStmt:
				if n.Def {
					s, slice := n.Y.(*ir.SliceExpr)
					defs[n] = !slice || s.Bounded()
				}
			case *ir.AssignListStmt:
				if call := splitSource(n); call != nil {
					defs[n] = verifiedAssignmentTemps(fn, directTarget(call).Type(), resultCallInit(n.Rhs[0]), n)
				} else if n.Def {
					defs[n] = true
				}
			case *ir.ReturnStmt:
				seen = true
				if x, ok := viewResults(fn, n, defs); !ok || x != nil && x != source {
					return true
				}
				if v.BoundedTrim {
					trim, ok := viewTrim(n.Results[0], source)
					return !ok || trim > v.MaxTrim
				}
			case *ir.AddrExpr:
				return n.X == source
			case *ir.ClosureExpr, *ir.GoDeferStmt:
				return true
			}
			if !writesIndex(n, source, nil) {
				return false
			}
			if source.Type().IsString() {
				as, ok := n.(*ir.AssignStmt)
				if ok && stringRebind(as, source) {
					return !defs[as.Y.(*ir.Name).Defn]
				}
				if !ok || advanceStep(as, source) == 0 {
					return true
				}
				return !as.Y.(*ir.SliceExpr).Bounded()
			}
			step := viewCursorStep(n, source)
			return v.BoundedTrim || step == nil || !step.Bounded()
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

// An assignment s = f(s) can bind the returned header to
// a new local. The old name keeps its lifetime and drop obligation.
// All subsequent uses see the new name, including uses in nested
// statements. A captured or addressed variable has observable identity.
func splitViewBindings(fn *ir.Func) {
	var candidates map[*ir.AssignStmt]*ir.Name
	new(lexicalScope).walk(fn.Body, func(stmt ir.Node, scope *lexicalScope) {
		if scope.repeated {
			return
		}
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Def || len(as.Init()) != 0 {
			return
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Curfn != fn || x.Class != ir.PPARAM && x.Class != ir.PAUTO || x.Addrtaken() || x.IsClosureVar() || x.AutoTemp() || as.Y == nil || (!x.Type().IsString() && !view(x.Type())) || !types.IdenticalStrict(x.Type(), as.Y.Type()) {
			return
		}
		switch v := as.Y.(type) {
		case *ir.CallExpr:
			if v.GoDefer || v.IsDDD || len(v.Init()) != 0 {
				return
			}
			if x.Type().IsString() {
				if directTarget(v) == nil || !slices.Contains(v.Args, ir.Node(x)) {
					return
				}
			} else if src, _ := returnViewInput(v); src != x {
				return
			}
		case *ir.Name:
			if !x.Type().IsString() || stringViewParent(v) != x || ir.Reassigned(v) {
				return
			}
		default:
			return
		}
		if candidates == nil {
			candidates = make(map[*ir.AssignStmt]*ir.Name)
		}
		candidates[as] = x
	})
	if len(candidates) == 0 {
		return
	}
	var captured ir.NameSet
	if anyWithHidden(fn, func(n ir.Node) bool {
		if cl, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range cl.Func.ClosureVars {
				captured.Add(v.Canonical())
			}
		}
		return n.Op() == ir.OGOTO
	}) {
		return
	}
	splitViewBlock(fn, fn.Body, candidates, captured, nil)
}

// A new header may live in a branch only if no use crosses the join.
// Inspect both branches with the same live-out set. An enclosing
// binding is renamed last, including its uses in the nested blocks.
func splitViewBlock(fn *ir.Func, body ir.Nodes, candidates map[*ir.AssignStmt]*ir.Name, captured, liveOut ir.NameSet) {
	if len(body) == 0 {
		return
	}
	// There are no enclosing loops, switches or jumps here.
	// A returning arm cannot carry a new header across its join.
	if leavesIteration(body) {
		liveOut = nil
	}
	later := maps.Clone(liveOut)
	var split bool
	for _, stmt := range slices.Backward(body) {
		switch n := stmt.(type) {
		case *ir.AssignStmt:
			if x := candidates[n]; x != nil && !captured.Has(x) && !liveOut.Has(x) {
				split = true
			}
		case *ir.BlockStmt:
			splitViewBlock(fn, n.List, candidates, captured, later)
		case *ir.IfStmt:
			splitViewBlock(fn, n.Body, candidates, captured, later)
			splitViewBlock(fn, n.Else, candidates, captured, later)
		}
		anyWithHidden(stmt, func(n ir.Node) bool {
			if x, ok := n.(*ir.Name); ok && x.Curfn == fn && x.Type() != nil && (x.Type().IsSlice() || x.Type().IsString()) {
				later.Add(x)
			}
			return false
		})
	}
	if !split {
		return
	}
	current := make(map[*ir.Name]*ir.Name)
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if x, ok := n.(*ir.Name); ok {
			if cur := current[x]; cur != nil {
				return cur
			}
			return x
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for _, stmt := range body {
		if len(current) != 0 {
			ir.EditChildrenWithHidden(stmt, edit)
		}
		if as, ok := stmt.(*ir.AssignStmt); ok {
			if x := candidates[as]; x != nil && !captured.Has(x) && !liveOut.Has(x) {
				next := bindOwnerSlot(fn, as, x.Type())
				next.DictIndex = x.DictIndex
				current[x] = next
			}
		}
	}
}
