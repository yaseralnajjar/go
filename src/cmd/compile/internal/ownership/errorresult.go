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

// A final unnamed error may follow one unnamed pointer-free result.
// The checked ABI replaces that error with static text and a presence
// bit. An empty message still denotes a non-nil error.
func errorSignature(sig *types.Type) bool {
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() {
		return false
	}
	n := sig.NumResults()
	return (n == 1 || n == 2 && plainResult(sig.Result(0).Type) && sig.Result(0).Sym == nil) &&
		sig.Result(n-1).Type == types.ErrorType && sig.Result(n-1).Sym == nil
}

func checkedErrorSignature(sig *types.Type) bool {
	n := sig.NumResults()
	return (n == 2 || n == 3 && plainResult(sig.Result(0).Type) && sig.Result(0).Sym == nil) &&
		sig.Result(n-2).Type == types.Types[types.TSTRING] && sig.Result(n-1).Type == types.Types[types.TBOOL]
}

func lowerErrorResults(pkg *ir.Package) {
	changed := make(map[*ir.Func]bool)
	for fn, fact := range pkg.OwnershipSummaries {
		if fact.ErrorResult {
			replaceResults(fn, 1, types.TSTRING, types.TBOOL)
			changed[fn] = true
		}
	}
	for _, fn := range pkg.Funcs {
		t := fn.Type()
		n := t.NumResults()
		if !concreteBody(fn) || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || !errorSignature(t) {
			continue
		}
		var returns []*ir.ReturnStmt
		valid := true
		ir.VisitList(fn.Body, func(v ir.Node) {
			if ret, ok := v.(*ir.ReturnStmt); ok {
				if len(ret.Results) != n || len(ret.Init()) != 0 || !staticMessage(ret.Results[n-1]) {
					valid = false
					return
				}
				returns = append(returns, ret)
			}
		})
		if !valid || len(returns) == 0 {
			continue
		}
		changed[fn] = true
		fact := pkg.OwnershipSummaries[fn]
		fact.ErrorResult = true
		saveSummary(pkg, fn, fact)
		for _, ret := range returns {
			msg := messageCall(ret.Results[n-1])
			var text ir.Node = ir.NewString(ret.Pos(), "")
			if msg != nil {
				text = msg.Args[0]
			}
			ret.Results[n-1] = text
			ret.Results = append(ret.Results, ir.NewBool(ret.Pos(), msg != nil))
		}

		replaceResults(fn, 1, types.TSTRING, types.TBOOL)
	}
	if len(changed) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { lowerErrorBindings(fn, changed) })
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
		inner := resultCallInit(as.Rhs[0])
		if inner == nil || !inner.Def || len(inner.Lhs) != 2 || len(inner.Rhs) != 1 || len(inner.Init()) != 2 {
			return nil, nil
		}
		holder, ok := as.Rhs[0].(*ir.ConvExpr)
		if !ok || holder.Op() != ir.OCONVNOP || holder.Type() != holder.X.Type() || holder.X != inner.Lhs[0] || as.Rhs[1] != inner.Lhs[1] {
			return nil, nil
		}
		for i, v := range inner.Lhs {
			tmp, ok := v.(*ir.Name)
			d, declared := inner.Init()[i].(*ir.Decl)
			if !ok || !declared || d.X != tmp || len(d.Init()) != 0 || !tmp.AutoTemp() || tmp.Addrtaken() || tmp.Defn != inner {
				return nil, nil
			}
		}
		call, _ := inner.Rhs[0].(*ir.CallExpr)
		return x, call
	}
	return nil, nil
}

func lowerErrorBindings(fn *ir.Func, changed map[*ir.Func]bool) {
	locals := make(map[*ir.Name]errorBinding)
	calls := make(map[*ir.CallExpr]bool)
	for i, x := range fn.Dcl {
		if x.Type() != types.ErrorType || x.Class != ir.PAUTO || x.Addrtaken() || x.AutoTemp() || x.IsClosureVar() {
			continue
		}
		dst, call := errorAssignment(x.Defn)
		if dst != x || call == nil || !changed[directTarget(call)] || call.GoDefer || len(call.Init()) != 0 {
			continue
		}
		text := fn.NewLocal(x.Pos(), typecheck.LookupNum(".errText", i), types.Types[types.TSTRING])
		present := fn.NewLocal(x.Pos(), typecheck.LookupNum(".errPresent", i), types.Types[types.TBOOL])
		locals[x] = errorBinding{text, present}
		calls[call] = true
	}

	// A presence proof lasts exactly for the arm it guards, or for the
	// remainder of the block if the nil path returns. The audit below
	// rejects any write or alias that could invalidate this fact.
	present := make(map[*ir.Name]bool)
	var edit func(ir.Node) ir.Node
	block := func(list ir.Nodes) {
		var added []*ir.Name
		for i, n := range list {
			var proved *ir.Name
			if stmt, ok := n.(*ir.IfStmt); ok {
				if x, nonNil := errorTest(stmt.Cond); locals[x].text != nil && !present[x] {
					nilArm := stmt.Body
					if nonNil {
						nilArm = stmt.Else
					}
					if len(nilArm) != 0 && nilArm[len(nilArm)-1].Op() == ir.ORETURN {
						proved = x
					}
				}
			}
			list[i] = edit(n)
			if proved != nil {
				present[proved] = true
				added = append(added, proved)
			}
		}
		for _, x := range added {
			delete(present, x)
		}
	}
	edit = func(n ir.Node) ir.Node {
		switch v := n.(type) {
		case *ir.IfStmt:
			x, nonNil := errorTest(v.Cond)
			block(v.Init())
			v.Cond = edit(v.Cond)
			old := present[x]
			if locals[x].text != nil {
				present[x] = nonNil
			}
			block(v.Body)
			if locals[x].text != nil {
				present[x] = !nonNil
			}
			block(v.Else)
			if locals[x].text != nil {
				present[x] = old
			}
			return v
		case *ir.LogicalExpr:
			if x, nonNil := errorTest(v.X); locals[x].text != nil && nonNil == (v.Op() == ir.OANDAND) {
				block(v.Init())
				v.X = edit(v.X)
				old := present[x]
				present[x] = true
				v.Y = edit(v.Y)
				present[x] = old
				return v
			}
		case *ir.CallExpr:
			if x := errorReceiver(v); present[x] {
				return locals[x].text
			}
		case *ir.BinaryExpr:
			if x, nonNil := errorTest(v); locals[x].present != nil {
				var val ir.Node = locals[x].present
				if !nonNil {
					val = typecheck.Expr(ir.NewUnaryExpr(v.Pos(), ir.ONOT, val))
				}
				return typecheck.Conv(val, v.Type())
			}
		case *ir.AssignStmt, *ir.AssignListStmt:
			x, call := errorAssignment(n)
			if b := locals[x]; b.text != nil {
				n = bindError(fn, n, x, b, call)
			}
		}
		ir.EditChildren(n, edit)
		return n
	}
	if len(locals) != 0 {
		block(fn.Body)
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
					reject(n, "error result requires a direct short declaration")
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
	call.SetType(call.Fun.Type().ResultsTuple())
	inner := ir.NewAssignListStmt(pos, ir.OAS2, nil, ir.Nodes{call})
	inner.Def = true
	as.Rhs = nil
	for _, result := range call.Fun.Type().Results() {
		tmp := typecheck.TempAt(pos, fn, result.Type)
		tmp.Defn = inner
		inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, tmp))
		inner.Lhs.Append(tmp)
		as.Rhs.Append(tmp)
	}
	as.Rhs[0] = ir.InitExpr(ir.Nodes{typecheck.Stmt(inner)}, as.Rhs[0])
	as.SetTypecheck(0)
	return typecheck.Stmt(as)
}
