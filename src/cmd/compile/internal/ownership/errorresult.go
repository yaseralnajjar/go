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

// A final error may follow one pointer-free result.
// The checked ABI replaces that error with static text and a presence
// bit. An empty message still denotes a non-nil error.
func errorSignature(sig *types.Type) bool {
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() {
		return false
	}
	n := sig.NumResults()
	return (n == 1 || n == 2 && plainResult(sig.Result(0).Type)) &&
		sig.Result(n-1).Type == types.ErrorType
}

func checkedErrorSignature(sig *types.Type) bool {
	n := sig.NumResults()
	return (n == 2 || n == 3 && plainResult(sig.Result(0).Type)) &&
		sig.Result(n-2).Type == types.Types[types.TSTRING] && sig.Result(n-1).Type == types.Types[types.TBOOL]
}

func lowerErrorResults(pkg *ir.Package) {
	changed := errorFunctions(pkg)
	if len(changed) == 0 {
		return
	}
	named := make(map[*ir.Func]*ir.Name)
	for fn := range changed {
		if fn.Sym().Pkg == types.LocalPkg {
			named[fn] = errorOutput(fn)
			fact := pkg.OwnershipSummaries[fn]
			fact.ErrorResult = true
			saveSummary(pkg, fn, fact)
		}
		replaceResults(fn, 1, types.TSTRING, types.TBOOL)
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
		ir.WithFunc(fn, func() { lowerErrorBindings(fn, changed, named[fn]) })
		if base.Errors() != 0 {
			return
		}
	}
}

func staticMessage(v ir.Node) bool {
	if ir.IsNil(v) && len(v.Init()) == 0 {
		return true
	}
	call := messageCall(v)
	return call != nil && ir.IsConst(call.Args[0], constant.String) && len(call.Args[0].Init()) == 0
}

type errorBinding struct{ text, present *ir.Name }

// Recognize the exact results and temporary nodes emitted by multiExpr.
// Reuse the existing first result and call. Do not discard a conversion,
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
		if !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || len(as.Rhs) != 2 {
			return nil, nil
		}
		x, ok := as.Lhs[1].(*ir.Name)
		if !ok || x.Defn != as {
			return nil, nil
		}
		return x, errorTuple(as.Rhs)
	}
	return nil, nil
}

func errorTuple(values ir.Nodes) *ir.CallExpr {
	if len(values) != 2 {
		return nil
	}
	inner := resultCallInit(values[0])
	if inner == nil || !inner.Def || len(inner.Lhs) != 2 || len(inner.Rhs) != 1 || len(inner.Init()) != 2 {
		return nil
	}
	holder, ok := values[0].(*ir.ConvExpr)
	if !ok || holder.Op() != ir.OCONVNOP || holder.Type() != holder.X.Type() || holder.X != inner.Lhs[0] || values[1] != inner.Lhs[1] {
		return nil
	}
	// The callee may already have its new signature. The expression
	// still carries the original tuple until checkedErrorValues runs.
	call, _ := inner.Rhs[0].(*ir.CallExpr)
	if !directErrorCall(call) || inner.Lhs[0] == inner.Lhs[1] {
		return nil
	}
	t := call.Type()
	sig := call.Fun.Type()
	if t == nil || !t.IsFuncArgStruct() || t.NumFields() != 2 || t.Field(1).Type != types.ErrorType ||
		sig.NumResults() == 0 || t.Field(0) != sig.Result(0) {
		return nil
	}
	for i, v := range inner.Lhs {
		tmp, ok := v.(*ir.Name)
		d, declared := inner.Init()[i].(*ir.Decl)
		if !ok || !declared || d.Op() != ir.ODCL || d.X != tmp || len(d.Init()) != 0 ||
			tmp.Class != ir.PAUTO || !tmp.AutoTemp() || tmp.Addrtaken() || tmp.Defn != inner ||
			!types.Identical(tmp.Type(), t.Field(i).Type) {
			return nil
		}
	}
	return call
}

func lowerErrorBindings(fn *ir.Func, changed map[*ir.Func]bool, output *ir.Name) {
	locals := make(map[*ir.Name]errorBinding)
	calls := make(map[*ir.CallExpr]bool)
	if output != nil {
		sig := fn.Type()
		n := sig.NumResults()
		locals[output] = errorBinding{sig.Result(n - 2).Nname.(*ir.Name), sig.Result(n - 1).Nname.(*ir.Name)}
	}
	for i, x := range fn.Dcl {
		call := errorDefinition(x)
		if !directErrorCall(call) || !changed[directTarget(call)] {
			continue
		}
		text := fn.NewLocal(x.Pos(), typecheck.LookupNum(".errText", i), types.Types[types.TSTRING])
		present := fn.NewLocal(x.Pos(), typecheck.LookupNum(".errPresent", i), types.Types[types.TBOOL])
		locals[x] = errorBinding{text, present}
		calls[call] = true
	}

	// A call used as a statement still evaluates all arguments. Use
	// ordinary tuple checking for it and for explicit blank results.
	mutable := make(map[*ir.Name]bool)
	ir.Visit(fn, func(n ir.Node) {
		if dst, _ := errorWrite(n); locals[dst].text != nil {
			mutable[dst] = true
		}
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
	if len(locals) != 0 || changed[fn] {
		g := errorGuards{fn: fn, mutable: mutable, changed: changed, calls: calls, locals: locals, present: make(map[*ir.Name]int)}
		g.block(fn.Body)
	}
	var audit func(ir.Node, ir.Node) bool
	audit = func(n, parent ir.Node) bool {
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
		if cl, ok := n.(*ir.ClosureExpr); ok {
			for _, x := range cl.Func.ClosureVars {
				if locals[x.Canonical()].text != nil {
					reject(n, "error result cannot be captured")
					return true
				}
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return audit(child, n) })
	}
	for _, n := range fn.Body {
		if audit(n, nil) {
			return
		}
	}
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return locals[x].text != nil })
}

func errorTest(n ir.Node) (*ir.Name, bool) {
	v, ok := n.(*ir.BinaryExpr)
	if !ok || len(v.Init()) != 0 || v.Op() != ir.OEQ && v.Op() != ir.ONE {
		return nil, false
	}
	x, y := v.X, v.Y
	if ir.IsNil(x) {
		x, y = y, x
	}
	if !ir.IsNil(y) || len(y.Init()) != 0 {
		return nil, false
	}
	name, _ := x.(*ir.Name)
	return name, v.Op() == ir.ONE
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

func bindError(fn *ir.Func, n ir.Node, x *ir.Name, b errorBinding, call *ir.CallExpr) ir.Node {
	pos := n.Pos()
	var as *ir.AssignListStmt
	init := ir.TakeInit(n)
	for _, v := range init {
		if d, ok := v.(*ir.Decl); ok && d.X == x {
			d.X = b.text
		}
	}
	init = append(init, ir.NewDecl(pos, ir.ODCL, b.present))
	if outer, ok := n.(*ir.AssignListStmt); ok {
		as = outer
		as.Lhs = append(as.Lhs[:1], b.text, b.present)
	} else {
		as = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{b.text, b.present}, nil)
		as.Def = true
	}
	as.SetInit(init)
	b.text.Defn, b.present.Defn = as, as
	as.Rhs = checkedErrorValues(fn, call)
	as.SetTypecheck(0)
	return typecheck.Stmt(as)
}

// Use the same result temporaries for binding and forwarding. The
// ordinary tuple verifier checks the complete assignment after lowering.
func checkedErrorValues(fn *ir.Func, call *ir.CallExpr) ir.Nodes {
	pos := call.Pos()
	call.SetType(call.Fun.Type().ResultsTuple())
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
