// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Strip the source error or its checked text and identity pair. A nil
// prefix means that the suffix is absent. A function returning only
// an error has a non-nil, empty prefix.
func errorPrefix(fields []*types.Field, lowered bool) []*types.Field {
	n := len(fields)
	if lowered {
		if n < 2 || fields[n-2].Type != types.Types[types.TSTRING] || fields[n-1].Type != types.Types[types.TSTRING] {
			return nil
		}
		return fields[:n-2]
	}
	if n == 0 || fields[n-1].Type != types.ErrorType {
		return nil
	}
	return fields[:n-1]
}

func errorViewType(sig *types.Type, lowered bool) *types.Type {
	if sig.IsVariadic() || sig.Recv() != nil {
		return nil
	}
	return sliceResultType(errorPrefix(sig.Results(), lowered))
}

func errorSignature(sig *types.Type) bool {
	return !sig.IsVariadic() && !sig.HasShape() && statusPrefix(sig, false)
}

func checkedErrorSignature(sig *types.Type) bool {
	return statusPrefix(sig, true)
}

func errorCallSignature(sig *types.Type) bool {
	return !sig.IsVariadic() && (!sig.HasShape() || shapeFunction(sig)) && validErrorResults(sig, false)
}

func loweredErrorCall(sig *types.Type) bool {
	return validErrorResults(sig, true)
}

// The error suffix and the ownership of the preceding results are
// independent. A view still needs a common source. Fresh results need
// individual allocation proofs and can have different element types.
func validErrorResults(sig *types.Type, lowered bool) bool {
	fields := errorPrefix(sig.Results(), lowered)
	if statusPrefix(sig, lowered) {
		return true
	}
	return sig.Recv() == nil && !sig.IsVariadic() && (ownedSliceResults(fields) || sliceResultType(fields) != nil || tupleText(sig, true, lowered) != nil)
}

// Methods can return static operation names alongside ordinary values
// and an error. Their literal origins are checked before any signature
// changes. Free functions can instead return owned or borrowed strings.
func statusPrefix(sig *types.Type, lowered bool) bool {
	fields := errorPrefix(sig.Results(), lowered)
	if sig.Recv() == nil {
		return plainPrefix(fields)
	}
	for _, f := range fields {
		if !copyResult(f.Type) {
			return false
		}
	}
	return fields != nil
}

// A private frame (including a specialized receiver) can prove static
// text directly from its body. Exported free functions retain their
// existing snapshot or view contract.
func literalStatus(fn *ir.Func, fields []*types.Field) bool {
	if fn.Sym().Pkg != types.LocalPkg || types.IsExported(fn.Sym().Name) || !concreteBody(fn) ||
		!slices.ContainsFunc(fields, func(f *types.Field) bool { return f.Type.IsString() }) {
		return false
	}
	return returnsLiteralText(fn, fields)
}

func returnsLiteralText(fn *ir.Func, fields []*types.Field) bool {
	for _, f := range fields {
		if !copyResult(f.Type) || f.Type.IsString() && f.Sym != nil {
			return false
		}
	}
	found := false
	bad := ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return false
		}
		found = true
		if len(ret.Results) != fn.Type().NumResults() || len(ret.Init()) != 0 {
			return true
		}
		for i, f := range fields {
			if f.Type.IsString() && (!ir.IsConst(ret.Results[i], constant.String) || len(ret.Results[i].Init()) != 0) {
				return true
			}
		}
		return false
	})
	return found && !bad
}

func plainPrefix(fields []*types.Field) bool {
	for _, field := range fields {
		if !plainResult(field.Type) {
			return false
		}
	}
	return fields != nil
}

func lowerErrorResults(pkg *ir.Package, matches errorMatches, counts countProofs) {
	// Direct calls pass the dictionary to the shape. An unused
	// function-value wrapper has no caller to consume a changed ABI.
	discardUnusedWrappers(pkg, func(fn *ir.Func) bool {
		return errorCallSignature(fn.Type()) && ir.Any(fn, func(n ir.Node) bool {
			target := directTarget(n)
			return target != nil && errorShape(target)
		})
	})
	for _, fn := range pkg.Funcs {
		explicitErrorZeros(fn)
		rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
			// Only now are all local and imported message constructors
			// known. Leave their static text and identity intact.
			if ret, ok := stmt.(*ir.ReturnStmt); ok && len(ret.Init()) == 0 {
				return bindTrailingError(fn, ret)
			}
			return splitErrorDecls(fn, stmt)
		})
	}
	plan := errorFunctions(pkg)
	changed := plan.changed
	inferCountParams(pkg, changed)
	named := make(map[*ir.Func]*ir.Name)
	for fn := range changed {
		if fn.Sym().Pkg == types.LocalPkg || shapeBody(fn) {
			fields := errorPrefix(fn.Type().Results(), false)
			if fn.Type().Recv() != nil && !plainPrefix(fields) && !returnsLiteralText(fn, fields) {
				reject(fn, "method returning text with an error requires an unnamed literal text result")
				return
			}
			named[fn] = errorOutput(fn)
			fact := pkg.OwnershipSummaries[fn]
			fact.ErrorResult = true
			fact.ErrorMode = plan.limited[fn]
			bound := methodCountBound(fn)
			// A method forwarding a proven count for every input
			// length has the same contract as a checked local read.
			// Otherwise retain the exact argument and the status
			// obligation, even when the error has a negative sentinel.
			if readCountSignature(fn.Type()) && fact.CountAllLengths {
				bound = countAnyLength
			}
			if bound != countUnknown {
				fact.CountParam = 0
				fact.CountAllLengths = bound == countAnyLength
			}
			fact.BoundedRead = bound != countUnknown && readCountSignature(fn.Type())
			fact.FiniteRead = fact.BoundedRead && finiteReader(fn)
			fact.ProgressRead = fact.BoundedRead && progressReader(fn)
			saveSummary(pkg, fn, fact)
		}
	}
	// All method and function counts are now available. Inspect their
	// original tuples before changing any signature or result temporary.
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { counts.cursorBounds(fn) })
		counts.recordUses(fn, nil)
	}
	for fn := range changed {
		replaceResults(fn, 1, types.TSTRING, types.TSTRING)
		if named[fn] != nil && base.Errors() == 0 {
			// Both slots belong to a named result. Recovery must read
			// the last committed pair after the deferred calls run.
			sig := fn.Type()
			for _, f := range sig.Results()[sig.NumResults()-2:] {
				f.Sym = f.Nname.Sym()
			}
		}
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { plan.lowerErrorBindings(fn, named[fn], matches) })
		if base.Errors() != 0 {
			return
		}
	}
	for _, fn := range pkg.Funcs {
		for s := range countWindows(fn) {
			counts.windows[s] = s.X.(*ir.Name)
			s.SetBounded(true)
		}
	}
}

func staticMessage(v ir.Node) bool {
	if _, tag := constantError(v); tag != "" {
		return true
	}
	if _, ok := sentinelName(v); ok {
		return true
	}
	if ir.IsNil(v) && len(v.Init()) == 0 {
		return true
	}
	call := messageCall(v)
	return call != nil && ir.IsConst(call.Args[0], constant.String) && len(call.Args[0].Init()) == 0
}

type errorBinding struct{ text, tag *ir.Name }

// Recognize the exact results and temporary nodes emitted by multiExpr.
// Reuse the leading results and call. Do not discard a conversion,
// initializer or assignment to a user-visible destination.
func errorAssignment(n ir.Node) (*ir.Name, *ir.CallExpr) {
	switch as := n.(type) {
	case *ir.AssignStmt:
		x, ok := as.X.(*ir.Name)
		call, _ := as.Y.(*ir.CallExpr)
		if ok && as.Def && x.Defn == as {
			return x, call
		}
	case *ir.AssignListStmt:
		if !as.Def || !errorDestinations(as) {
			return nil, nil
		}
		x, ok := as.Lhs[len(as.Lhs)-1].(*ir.Name)
		if !ok || x.Defn != as {
			return nil, nil
		}
		return x, trailingErrorCall(as.Rhs)
	}
	return nil, nil
}

// Bounds proofs apply only to a count followed immediately by its error.
func errorTuple(values ir.Nodes) *ir.CallExpr {
	if len(values) != 2 {
		return nil
	}
	return trailingErrorCall(values)
}

func trailingErrorCall(values ir.Nodes) *ir.CallExpr {
	n := len(values)
	if n < 2 {
		return nil
	}
	inner := resultCallInit(values[0])
	if inner == nil || !inner.Def || len(inner.Lhs) != n || len(inner.Rhs) != 1 {
		return nil
	}
	call, _ := inner.Rhs[0].(*ir.CallExpr)
	if !directErrorCall(call) {
		return nil
	}
	// The callee may already have its new signature. The expression
	// still carries the original tuple until checkedErrorValues runs.
	t := call.Type()
	sig := call.Fun.Type()
	if t == nil || !t.IsFuncArgStruct() || t.NumFields() != n || t.Field(n-1).Type != types.ErrorType ||
		!(sig.NumResults() == n && errorCallSignature(sig) || sig.NumResults() == n+1 && loweredErrorCall(sig)) {
		return nil
	}
	for i := 0; i < n-1; i++ {
		if !types.Identical(t.Field(i).Type, sig.Result(i).Type) ||
			call.Fun.Op() != ir.OMETHEXPR && t.Field(i) != sig.Result(i) {
			return nil
		}
	}
	tmp, ok := inner.Lhs[0].(*ir.Name)
	if !ok || !verifiedTemps(tmp.Curfn, t.Fields(), inner, values) {
		return nil
	}
	return call
}

func (p errorPlan) lowerErrorBindings(fn *ir.Func, output *ir.Name, matches errorMatches) {
	changed := p.changed
	locals := make(map[*ir.Name]errorBinding)
	calls := make(map[*ir.CallExpr]bool)
	if output != nil {
		sig := fn.Type()
		n := sig.NumResults()
		locals[output] = errorBinding{sig.Result(n - 2).Nname.(*ir.Name), sig.Result(n - 1).Nname.(*ir.Name)}
	}
	var origins errorOrigins
	for i, x := range fn.Dcl {
		root := origins.source(x)
		call := errorDefinition(root)
		if directErrorCall(call) && changed[errorTarget(call)] {
			calls[call] = true
		} else if !staticErrorLocal(root) {
			continue
		}
		text := fn.NewLocal(x.Pos(), typecheck.LookupNum(".errText", i), types.Types[types.TSTRING])
		tag := fn.NewLocal(x.Pos(), typecheck.LookupNum(".errTag", i), types.Types[types.TSTRING])
		locals[x] = errorBinding{text, tag}
	}

	// A call used as a statement still evaluates all arguments. Use
	// ordinary tuple checking for it and for explicit blank results.
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(list *ir.Nodes) {
			for i, stmt := range *list {
				if replacement, call := discardError(fn, stmt, changed, locals); replacement != nil {
					(*list)[i] = replacement
					if call != nil {
						calls[call] = true
					}
				}
			}
		})
	})
	if len(changed) != 0 || len(locals) != 0 || len(typecheck.Target.OwnershipSentinels) != 0 {
		g := errorGuards{fn: fn, errorPlan: p, matches: matches, calls: calls, locals: locals}
		g.proveUses()
		for i, stmt := range fn.Body {
			fn.Body[i] = g.edit(stmt)
		}
	}
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		parent := w.parent
		if x, ok := n.(*ir.Name); ok {
			if locals[x.Canonical()].text != nil {
				reject(n, "error result requires a nil test or guarded Error call")
				return true
			}
			if x.Class == ir.PFUNC && changed[x.Func] {
				call, ok := parent.(*ir.CallExpr)
				if !ok || !calls[call] || call.Fun != x {
					reject(n, "error result requires a checked binding, return or discard")
					return true
				}
			}
		}
		if sel, ok := n.(*ir.SelectorExpr); ok && sel.Selection != nil && (sel.Op() == ir.OMETHEXPR || sel.Op() == ir.OMETHVALUE || sel.Op() == ir.ODOTMETH) {
			if x := ir.MethodExprName(sel); x != nil && changed[x.Func] {
				call, ok := parent.(*ir.CallExpr)
				if !ok || !calls[call] || call.Fun != sel || errorTarget(call) != x.Func {
					reject(sel, "error method requires a direct checked call")
					return true
				}
			}
		}
		if cl, ok := n.(*ir.ClosureExpr); ok {
			for _, x := range cl.Func.ClosureVars {
				if locals[x.Canonical()].text != nil {
					reject(n, "error result cannot be captured")
					return true
				}
			}
		}
		return w.children(n)
	}
	for _, n := range fn.Body {
		if w.visit(n) {
			return
		}
	}
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return locals[x].text != nil })
}

func errorTestTag(v ir.Node) (string, bool) {
	if len(v.Init()) != 0 {
		return "", false
	}
	if ir.IsNil(v) {
		return "", true
	}
	if x, ok := sentinelName(v); ok {
		return sentinelTag(x), true
	}
	if tag, ok := errnoConstant(v); ok {
		return tag, true
	}
	_, tag := errorCode(v)
	return tag, tag != ""
}

// Return the binding, the constant tag it is being compared with
// and the truth value on which the binding is known to be non-nil.
func errorTest(n ir.Node) (*ir.Name, string, bool) {
	v, ok := n.(*ir.BinaryExpr)
	if !ok || len(v.Init()) != 0 || v.Op() != ir.OEQ && v.Op() != ir.ONE {
		return nil, "", false
	}
	x, y := v.X, v.Y
	for range 2 {
		if name, ok := x.(*ir.Name); ok {
			if tag, ok := errorTestTag(y); ok {
				if tag == "" {
					return name, tag, v.Op() == ir.ONE
				}
				if name.Type() == types.ErrorType {
					return name, tag, v.Op() == ir.OEQ
				}
			}
		}
		x, y = y, x
	}
	return nil, "", false
}

func errorReceiver(call *ir.CallExpr) *ir.Name {
	if call.Op() != ir.OCALLINTER || len(call.Init()) != 0 || call.GoDefer || len(call.Args) != 0 || len(call.KeepAlive) != 0 {
		return nil
	}
	sel, ok := call.Fun.(*ir.SelectorExpr)
	if !ok || sel.Sel.Name != "Error" || len(sel.Init()) != 0 {
		return nil
	}
	x, _ := sel.X.(*ir.Name)
	return x
}

func (g *errorGuards) bindError(n ir.Node, x *ir.Name, b errorBinding, call *ir.CallExpr) ir.Node {
	pos := n.Pos()
	var as *ir.AssignListStmt
	init := ir.TakeInit(n)
	for _, v := range init {
		if d, ok := v.(*ir.Decl); ok && d.X == x {
			d.X = b.text
		}
	}
	init = append(init, ir.NewDecl(pos, ir.ODCL, b.tag))
	if outer, ok := n.(*ir.AssignListStmt); ok {
		as = outer
		as.Lhs = append(as.Lhs[:len(as.Lhs)-1], b.text, b.tag)
	} else {
		as = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{b.text, b.tag}, nil)
		as.Def = true
	}
	as.SetInit(init)
	b.text.Defn, b.tag.Defn = as, as
	if call != nil {
		as.Rhs = checkedErrorValues(g.fn, call)
	} else {
		as.Rhs = g.expand(n, ir.Nodes{n.(*ir.AssignStmt).Y})
	}
	as.SetTypecheck(0)
	return typecheck.Stmt(as)
}

// Use the same result temporaries for binding and forwarding. The
// ordinary tuple verifier checks the complete assignment after lowering.
func checkedErrorValues(fn *ir.Func, call *ir.CallExpr) ir.Nodes {
	refreshErrorCall(call, errorTarget(call))
	return callValues(fn, call)
}

func refreshErrorCall(call *ir.CallExpr, target *ir.Func) {
	if sel, ok := call.Fun.(*ir.SelectorExpr); ok {
		// The method expression has an explicit receiver parameter.
		// Preserve that argument list and share the verified result
		// fields with the concrete method.
		sel.SetType(types.NewSignature(nil, sel.Type().Params(), target.Type().Results()))
	}
	call.SetType(call.Fun.Type().ResultsTuple())
}

// Build the same N:1 tuple as noder.multiExpr, with no conversions.
// The first result carries the call so it is evaluated exactly once.
func callValues(fn *ir.Func, call *ir.CallExpr) ir.Nodes {
	pos := call.Pos()
	inner := ir.NewAssignListStmt(pos, ir.OAS2, nil, ir.Nodes{call})
	inner.Def = true
	var values ir.Nodes
	for _, result := range call.Fun.Type().Results() {
		tmp := typecheck.TempAt(pos, fn, result.Type)
		tmp.Defn = inner
		inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, tmp))
		inner.Lhs.Append(tmp)
		values.Append(tmp)
	}
	values[0] = ir.InitExpr(ir.Nodes{typecheck.Stmt(inner)}, values[0])
	return values
}
