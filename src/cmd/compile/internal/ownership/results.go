// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func plainResult(t *types.Type) bool { return scalar(t) || smallAggregate(t) }

func copyResult(t *types.Type) bool { return plainResult(t) || t.IsString() }

func resultsMatch(sig *types.Type, match func(*types.Type) bool) bool {
	for _, f := range sig.Results() {
		if !match(f.Type) {
			return false
		}
	}
	return true
}

func copyResults(sig *types.Type) bool   { return resultsMatch(sig, copyResult) }
func plainResults(sig *types.Type) bool  { return resultsMatch(sig, plainResult) }
func scalarResults(sig *types.Type) bool { return resultsMatch(sig, scalar) }

// replaceResults changes the checked calling convention only after
// type checking. Keep the leading result fields and parameter names
// referenced by the body. An imported declaration has no local slots.
// An instantiated body has slots even when its symbol belongs to an import.
func replaceResults(fn *ir.Func, drop int, extra ...types.Kind) {
	var fields []*types.Type
	for _, kind := range extra {
		fields = append(fields, types.Types[kind])
	}
	replaceResultTypes(fn, drop, fields...)
}

func checkedIntrinsic(fn *ir.Func) bool {
	fact := typecheck.Target.OwnershipSummaries[fn]
	return fact.Unwinds && exportedSignal(fn, fact) &&
		(fn.Sym().Pkg != types.LocalPkg || base.Flag.Std && concreteBody(fn))
}

func replaceResultTypes(fn *ir.Func, drop int, extra ...*types.Type) {
	end := fn.Type().NumResults()
	replaceResultRange(fn, end-drop, end, extra...)
}

// Replace only [start,end). Untouched result fields retain their
// identity in both the method directory and the caller's tuple.
func replaceResultRange(fn *ir.Func, start, end int, extra ...*types.Type) {
	// A checked, exported Go implementation can carry a failure
	// result. Its summary disables SSA substitution on both sides of
	// the package boundary. Intrinsic-only stubs have no such ABI.
	if ir.IsIntrinsicSym(fn.Sym()) && !checkedIntrinsic(fn) {
		reject(fn, "cannot change the result convention of an intrinsic")
		return
	}
	sig := fn.Type()
	results := slices.Clone(sig.Results()[:start])
	local := fn.Sym().Pkg == types.LocalPkg || shapeBody(fn)
	firstResult := len(sig.RecvParams())
	if local && start != end {
		fn.Dcl = slices.Delete(fn.Dcl, firstResult+start, firstResult+end)
	}
	for _, t := range extra {
		f := types.NewField(fn.Pos(), nil, t)
		if local {
			out := ir.NewNameAt(f.Pos, fn.Sym().Pkg.LookupNum("~r", len(results)), f.Type)
			out.Class, out.Curfn = ir.PPARAMOUT, fn
			f.Nname = out
			fn.Dcl = slices.Insert(fn.Dcl, firstResult+len(results), out)
		}
		results = append(results, f)
	}
	results = append(results, sig.Results()[end:]...)
	fn.Pragma |= ir.Noinline
	next := types.NewSignature(sig.Recv(), sig.Params(), results)
	if sig.HasShape() {
		next.SetHasShape(true)
	}
	fn.Nname.SetType(next)
}

// multiExpr in noder assigns the call to temporaries in the initializer
// of its first result. Keep that assignment at its original evaluation point.
func resultCallInit(v ir.Node) *ir.AssignListStmt {
	if init := v.Init(); len(init) == 1 && init[0].Op() == ir.OAS2FUNC {
		return init[0].(*ir.AssignListStmt)
	}
	return nil
}

// The first result of a tuple owns the call. Never copy its temporaries
// into a different function or evaluate the call once per projection.
func resultInvocation(values ir.Nodes) *ir.CallExpr {
	if len(values) == 0 {
		return nil
	}
	if len(values) == 1 {
		call, _ := values[0].(*ir.CallExpr)
		return call
	}
	if as := resultCallInit(values[0]); as != nil && as.Def && len(as.Rhs) == 1 {
		call, _ := as.Rhs[0].(*ir.CallExpr)
		return call
	}
	return nil
}

func (c *checker) assignCallResults(n, inner *ir.AssignListStmt) {
	if len(n.Rhs) != len(n.Lhs) || !inner.Def {
		reject(n, "invalid multiple-result assignment")
		return
	}
	tuple := viewTuple(n)
	text := tupleTextOwners(n)
	if text != nil {
		for _, x := range text {
			if c.strings[x] != n || c.live[x] != 0 || x.Curfn != c.fn {
				reject(n, "invalid owned string result binding")
				return
			}
		}
		tuple = inner.Rhs[0].(*ir.CallExpr)
		tuple.NoInline = true
	}
	if !c.checkResultTemps(inner, n.Rhs, 0, tuple) {
		return
	}
	if text == nil && tuple != nil && !c.bindViewTuple(n, tuple) {
		return
	}
	for i, dst := range n.Lhs {
		if ir.IsBlank(dst) {
			continue
		}
		name, ok := dst.(*ir.Name)
		if !ok || !types.Identical(name.Type(), inner.Lhs[i].Type()) || !copyResult(name.Type()) && (tuple == nil || !view(name.Type())) {
			reject(dst, "unsupported multiple-result destination, assign the results to plain variables first")
			return
		}
		if tuple != nil && view(name.Type()) {
			continue
		}
		if slices.Contains(text, name) {
			c.declare(name)
			c.heap = append(c.heap, name)
		} else if c.strings[name] == n {
			if c.live[name] != 0 || splitSource(n) == nil {
				reject(n, "invalid string view result binding")
				return
			}
			c.declare(name)
			c.setExtent(name, extent{})
		} else {
			c.write(name)
		}
	}
}

// A concrete instantiation wrapper returns its shaped function's results.
// RewriteMultiValueCall puts the assignment on the return, rather than on
// the first operand. It declares its temporaries without setting Defn.
func (c *checker) resultWrapper(ret *ir.ReturnStmt) bool {
	if !c.fn.Wrapper() || !c.fn.Dupok() || c.fn.Type().NumResults() < 2 {
		return false
	}
	inner := resultCallInit(ret)
	if len(c.fn.Body) != 1 || c.fn.Body[0] != ret || inner == nil || inner.Def || len(ret.Results) != c.fn.Type().NumResults() {
		reject(ret, "invalid multiple-result instantiation wrapper")
		return true
	}
	c.forwardResults(ret, inner, -1)
	return true
}

func (c *checker) forwardResults(ret *ir.ReturnStmt, inner *ir.AssignListStmt, holder int) {
	var tuple *ir.CallExpr
	if typecheck.Target.OwnershipSummaries[c.fn].View.Dynamic {
		tuple, _ = forwardTuple(c.fn, ret)
		if tuple == nil || stableViewSource(c.fn, viewSource(tuple)) != viewParameter(c.fn) {
			reject(ret, "returned views require the original slice parameter")
			return
		}
	}
	if c.checkResultTemps(inner, ret.Results, holder, tuple) && tuple != nil {
		c.recordViewCall(tuple, ir.OwnershipViewCall{Source: viewSource(tuple), Return: ret})
	}
}

// holder is the result carrying the call initializer. It is normally
// the first result, but a projection carries it on the selected result.
// A shape wrapper puts the initializer on the return itself (holder -1).
func (c *checker) checkResultTemps(inner *ir.AssignListStmt, values ir.Nodes, holder int, tuple *ir.CallExpr) bool {
	count := len(values)
	if count < 2 || len(inner.Lhs) != count || len(inner.Init()) != count || len(inner.Rhs) != 1 {
		reject(inner, "invalid multiple-result assignment")
		return false
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 {
		reject(inner, "multiple results require a direct function call")
		return false
	}
	// A method expression includes its receiver in the callable
	// signature. checkedCall verifies the concrete method and receiver
	// after we have checked the ordinary result temporaries.
	sig := call.Fun.Type()
	direct := false
	switch fn := call.Fun.(type) {
	case *ir.Name:
		direct = fn.Class == ir.PFUNC && fn.Func != nil && sig.Recv() == nil
	case *ir.SelectorExpr:
		direct = fn.Op() == ir.OMETHEXPR && inner.Def
	}
	fn := directTarget(call)
	if ownedTextTuple(fn) && call != tuple {
		reject(call, "owned string result requires a fresh local or a discard")
		return false
	}
	fallible := c.signals.value(fn) && !returnsOwnedSlice(fn)
	matches := call.Type() == sig.ResultsTuple() && sig.NumResults() == count
	if fallible {
		// declare appended a bit to the function signature. The call
		// still carries the tuple of the original result fields.
		matches = inner.Def && !call.GoDefer && sig.NumResults() == count+1 &&
			pendingSignalTuple(call, sig)
	}
	if !direct || !matches || !copyResults(sig) && call != tuple || !inner.Def && !sig.HasShape() {
		reject(call, "multiple results require a direct function with copyable results")
		return false
	}
	var init *ir.ConvExpr
	if holder != -1 {
		if holder < 0 || holder >= len(values) {
			reject(inner, "invalid multiple-result index")
			return false
		}
		init, _ = values[holder].(*ir.ConvExpr)
		if init == nil || init.Op() != ir.OCONVNOP || init.Type() != init.X.Type() || resultCallInit(init) != inner {
			reject(inner, "unsupported multiple-result conversion")
			return false
		}
	} else if inner.Def || fallible {
		reject(inner, "missing multiple-result initializer")
		return false
	}
	seen := make(map[*ir.Name]bool, count)
	for i, src := range values {
		if i == holder {
			src = init.X
		}
		tmp, ok := src.(*ir.Name)
		decl, declared := inner.Init()[i].(*ir.Decl)
		if !ok || !declared || decl.Op() != ir.ODCL || decl.X != tmp || len(decl.Init()) != 0 || seen[tmp] ||
			tmp != inner.Lhs[i] || tmp.Curfn != c.fn || !tmp.AutoTemp() || tmp.Class != ir.PAUTO ||
			tmp.Addrtaken() || inner.Def && tmp.Defn != inner || !inner.Def && tmp.Defn != nil ||
			!types.Identical(tmp.Type(), sig.Result(i).Type) {
			reject(src, "invalid temporary for multiple-result assignment")
			return false
		}
		seen[tmp] = true
	}
	c.checkedCall(call, false)
	if fallible {
		// Keep the declarations outside the guard block. The values are
		// read only after the failure edge has returned.
		decls := ir.TakeInit(inner)
		// The reader may have used the caller's concrete types for
		// the temporaries of a shape call. The guarded tuple must
		// match the callee's signature exactly, including its final
		// failure bit. Convert only on the success edge.
		var copies ir.Nodes
		for i, dst := range inner.Lhs {
			result := sig.Result(i).Type
			if dst.Type() == result {
				continue
			}
			if !recoveryShape(fn) || !result.IsShape() || !scalar(result) {
				reject(call, "panicking call requires exact result types")
				return false
			}
			tmp := typecheck.TempAt(call.Pos(), c.fn, result)
			inner.Lhs[i] = tmp
			tmp.Defn = inner
			as := ir.NewAssignStmt(call.Pos(), dst, typecheck.ConvNop(tmp, dst.Type()))
			dst.(*ir.Name).Defn = as
			copies.Append(typecheck.Stmt(as))
		}
		decls.Append(c.resultGuard(inner, call, fn, nil))
		init.SetInit(append(decls, copies...))
	}
	return true
}

// currentResults reads the source-level result slots, excluding any
// private failure bit. A failed call must not expose a partial result.
func (c *checker) currentResults(pos src.XPos, success bool) ir.Nodes {
	fields := c.fn.Type().Results()
	if c.signals[c.fn] != nil {
		fields = fields[:len(fields)-1]
	}
	values := make(ir.Nodes, len(fields))
	for i, f := range fields {
		if !success || f.Sym == nil || f.Sym.IsBlank() {
			values[i] = ir.NewZero(pos, f.Type)
		} else {
			values[i] = f.Nname.(*ir.Name)
		}
	}
	return values
}

// tupleReturn preserves Go's parallel return assignment. Evaluate the
// operands together before running any deferred calls or releasing storage.
// A deferred callee may read or change a named result.
func (c *checker) tupleReturn(ret *ir.ReturnStmt) ir.Node {
	text := ownedText(c.fn)
	exit := frameExit(nil)
	if text != nil {
		if len(ret.Results) != c.fn.Type().NumResults() {
			reject(ret, "missing owned string result")
			return ret
		}
		for i := range text {
			if !text.owns(i) {
				continue
			}
			root := c.transferText(ret.Results[i])
			if root == nil {
				return ret
			}
			if exit.moved.Has(root) {
				reject(ret.Results[i], "string allocation transferred twice")
				return ret
			}
			exit.moved.Add(root)
		}
	}
	if len(ret.Results) > 0 && resultCallInit(ret.Results[0]) != nil {
		// As in a short declaration, noder attached the call and all
		// output temporaries to the first value.
		first, ok := ret.Results[0].(*ir.ConvExpr)
		inner := resultCallInit(ret.Results[0])
		if !ok || first.Op() != ir.OCONVNOP || first.Type() != first.X.Type() || !inner.Def {
			reject(ret, "invalid forwarded call results")
			return ret
		}
		c.forwardResults(ret, inner, 0)
	} else {
		for i, v := range ret.Results {
			if text.owns(i) {
				continue
			}
			if typecheck.Target.OwnershipSummaries[c.fn].View.Dynamic && v.Type().IsSlice() {
				c.returnView(ret, v)
			} else {
				c.copyOperand(v)
			}
		}
	}
	if c.signals.value(c.fn) {
		if len(ret.Results) == 0 {
			ret.Results = c.currentResults(ret.Pos(), true)
		}
		ret.Results = append(ret.Results, ir.NewZero(ret.Pos(), types.Types[types.TBOOL]))
	}
	pos := ret.Pos()
	// Keep the private cancellation flag literal on every exit. User
	// results still follow the normal evaluation and defer convention.
	cancel := typecheck.Target.OwnershipCancel[c.fn]
	if cancel && len(ret.Results) == 0 {
		values := c.currentResults(pos, true)
		ret.Results = values[:len(values)-1]
	}
	if len(c.heap) == 0 && len(c.defers) == 0 {
		if cancel {
			ret.Results.Append(ir.NewBool(pos, false))
		}
		return ret
	}
	body := ir.TakeInit(ret)
	if len(ret.Results) > 0 {
		// A checked header refers only to caller storage. Stage all
		// other results together before dropping the frame.
		dst := make(ir.Nodes, 0, len(ret.Results))
		src := make(ir.Nodes, 0, len(ret.Results))
		for i, v := range ret.Results {
			if len(c.defers) == 0 && borrowedResultHeader(c.fn, i, v) {
				continue
			}
			result := c.fn.Type().Result(i)
			if len(c.defers) != 0 {
				ret.Results[i] = result.Nname.(*ir.Name)
			} else {
				ret.Results[i] = typecheck.TempAt(pos, c.fn, result.Type)
			}
			if text.owns(i) {
				// A full, immutable header has no side effects. Save it
				// independently so the drop audit can follow the move.
				body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, ret.Results[i], v)))
				continue
			}
			dst.Append(ret.Results[i])
			src.Append(v)
		}
		if len(dst) == 1 {
			body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, dst[0], src[0])))
		} else if len(dst) > 1 {
			body.Append(typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, dst, src)))
		}
	}
	if cancel {
		ret.Results.Append(ir.NewBool(pos, false))
	}
	body = append(body, c.deferredCalls()...)
	body = append(body, c.cleanup(pos, exit)...)
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(body, ret)))
}

// deadlocals replaces an unused assignment with "_ = 0". Verify the
// original temporary in the inner call for each such discard. The
// first result carries the call itself and cannot be discarded this way.
func verifiedAssignmentTemps(fn *ir.Func, sig *types.Type, inner, outer *ir.AssignListStmt) bool {
	if outer == nil || !inner.Def || len(outer.Lhs) != len(outer.Rhs) || len(inner.Lhs) != len(outer.Rhs) {
		return false
	}
	values := outer.Rhs
	cloned := false
	for i, v := range values {
		if i == 0 || outer.Lhs[i] != ir.BlankNode || v.Op() != ir.OLITERAL || len(v.Init()) != 0 || v.Pos() != base.AutogeneratedPos ||
			v.Type() != types.Types[types.TINT] || !integerLiteral(v, 0) {
			continue
		}
		if !cloned {
			values = slices.Clone(values)
			cloned = true
		}
		values[i] = inner.Lhs[i]
	}
	return verifiedResultTemps(fn, sig, inner, values)
}

// Reconstruct the result-to-temporary correspondence independently of
// checkResultTemps. No declaration, conversion or use may be substituted.
func verifiedResultTemps(fn *ir.Func, sig *types.Type, inner *ir.AssignListStmt, values ir.Nodes) bool {
	return verifiedTemps(fn, sig.Results(), inner, values)
}

// A tuple can still have its original type when we have already
// changed the callee's result convention. Verify the temporaries
// against the fields that were used when the tuple was formed.
func verifiedTemps(fn *ir.Func, fields []*types.Field, inner *ir.AssignListStmt, values ir.Nodes) bool {
	return verifiedTempsAt(fn, fields, inner, values, 0)
}

func verifiedTempsAt(fn *ir.Func, fields []*types.Field, inner *ir.AssignListStmt, values ir.Nodes, holder int) bool {
	if len(inner.Lhs) != len(values) || len(inner.Init()) != len(values) || len(fields) != len(values) {
		return false
	}
	for i, v := range values {
		if i == holder && inner.Def {
			conv, ok := v.(*ir.ConvExpr)
			if !ok || conv.Op() != ir.OCONVNOP || conv.Type() != conv.X.Type() || sliceCallInit(conv) != inner {
				return false
			}
			v = conv.X
		}
		tmp, ok := v.(*ir.Name)
		if !ok || tmp != inner.Lhs[i] || tmp.Curfn != fn || !tmp.AutoTemp() || tmp.Class != ir.PAUTO ||
			tmp.Addrtaken() || tmp.Esc() == ir.EscHeap || !types.Identical(tmp.Type(), fields[i].Type) {
			return false
		}
		decl, ok := inner.Init()[i].(*ir.Decl)
		if !ok || decl.Op() != ir.ODCL || decl.X != tmp || len(decl.Init()) != 0 || slices.Contains(inner.Lhs[:i], v) ||
			inner.Def && tmp.Defn != inner || !inner.Def && tmp.Defn != nil {
			return false
		}
	}
	return true
}

// A fallible value call retains its original tuple until the guard
// consumes the private failure bit. Every preceding slot must match.
func pendingSignalTuple(call *ir.CallExpr, sig *types.Type) bool {
	return failureBit(sig) && call.Type() != nil && call.Type().IsFuncArgStruct() &&
		slices.Equal(call.Type().Fields(), sig.Results()[:sig.NumResults()-1])
}

// Only accept the operand-free zero values emitted for recovery and cancellation.
// Even a literal whose fields all evaluate to zero can have effects.
func zeroResultOperand(v ir.Node) bool {
	if len(v.Init()) != 0 {
		return false
	}
	if v.Op() == ir.OLITERAL {
		return ir.IsZero(v)
	}
	lit, ok := v.(*ir.CompLitExpr)
	if !ok || !smallAggregate(lit.Type()) || len(lit.List) != 0 || lit.Prealloc != nil || lit.RType != nil {
		return false
	}
	return lit.Op() == ir.OSTRUCTLIT && lit.Type().IsStruct() || lit.Op() == ir.OARRAYLIT && lit.Type().IsArray()
}
