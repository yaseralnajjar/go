// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// assertion recognizes v, ok := x.(T) for a concrete T. Verify both
// assignments from the unified reader before replacing either one.
func (plan *interfacePlan) assertion(as *ir.AssignListStmt) *interfaceParam {
	if as.Op() != ir.OAS2 || !as.Def || len(as.Rhs) != 2 || len(as.Lhs) != 2 {
		return nil
	}
	v, ok := as.Lhs[0].(*ir.Name)
	if !ok || v.Type().IsInterface() || v.Curfn == nil || !guardPair(v.Curfn, as, false) {
		return nil
	}
	test := guardedAssertion(v.Curfn, as)
	if test == nil {
		return nil
	}
	x, ok := test.X.(*ir.Name)
	if !ok || x.Curfn != v.Curfn || len(x.Init()) != 0 {
		return nil
	}
	return plan.formals[x]
}

// Every actual argument was verified before the signature changed.
// The parameter now has a single dynamic type, even for a typed nil.
// Keep the switch and its initializer so break and label targets retain
// their meaning. The selected case is an ordinary unconditional case.
func (plan *interfacePlan) selectTypeTests(fn *ir.Func) {
	var dead discardedLocals
	ir.VisitList(fn.Body, func(n ir.Node) {
		if as, ok := n.(*ir.AssignListStmt); ok {
			if p := plan.assertion(as); p != nil {
				// A failed assertion produces the zero value, even if another
				// type has the same layout. Keep both source declarations.
				t := as.Lhs[0].Type()
				match := types.IdenticalStrict(t, p.concrete)
				var value ir.Node = p.name
				if !match {
					value = ir.NewZero(as.Pos(), t)
				}
				success := ir.NewBool(as.Pos(), match)
				success.SetType(as.Lhs[1].Type())
				ir.Visit(as.Rhs[0], dead.collect)
				as.Rhs = ir.Nodes{value, success}
			}
			return
		}
		sw, ok := n.(*ir.SwitchStmt)
		if !ok {
			return
		}
		tag, ok := sw.Tag.(*ir.TypeSwitchGuard)
		if !ok {
			return
		}
		x, _ := tag.X.(*ir.Name)
		p := plan.formals[x]
		if p == nil || x.Curfn != fn {
			return
		}
		selected, ok := concreteCase(sw, p.concrete)
		if !ok {
			reject(sw, "type switch requires static case types")
			return
		}
		for _, cl := range sw.Cases {
			if cl != selected {
				ir.Visit(cl, dead.collect)
			}
		}
		sw.Tag = nil
		sw.Cases = nil
		if selected == nil {
			return
		}
		if v := selected.Var; v != nil {
			if v.Curfn != fn || v.Class != ir.PAUTO || v.Defn != tag || v.Addrtaken() || v.IsClosureVar() {
				reject(v, "type switch needs a local case binding")
				return
			}
			if v.Type().IsInterface() {
				if !caseMethods(selected.Body, v, x) {
					reject(v, "type switch interface binding requires an immediate method call")
					return
				}
				dead.Add(v)
			} else if !types.IdenticalStrict(v.Type(), p.concrete) {
				reject(v, "type switch binding does not match the argument type")
				return
			} else {
				as := ir.NewAssignStmt(v.Pos(), v, x)
				as.Def = true
				v.Defn = as
				as.PtrInit().Append(ir.NewDecl(v.Pos(), ir.ODCL, v))
				selected.Body = append(ir.Nodes{typecheck.Stmt(as)}, selected.Body...)
			}
			selected.Var = nil
		}
		selected.List = nil
		sw.Cases = []*ir.CaseClause{selected}
	})
	dead.remove(fn)
}

// Both type switches and optional method guards can discard entire
// subtrees. Implicit case variables have no separate ODCL node.
type discardedLocals struct{ ir.NameSet }

func (dead *discardedLocals) collect(n ir.Node) {
	switch n := n.(type) {
	case *ir.Decl:
		dead.Add(n.X)
	case *ir.CaseClause:
		if n.Var != nil {
			dead.Add(n.Var)
		}
	}
}
func (dead *discardedLocals) remove(fn *ir.Func) {
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return x.Class == ir.PAUTO && dead.Has(x) })
}

// An interface case can narrow the method set without a runtime box.
// Every use must read the same receiver. Captures were ruled out while
// checking the original signature.
func caseMethods(body ir.Nodes, v, x *ir.Name) bool {
	var calls []*ir.CallExpr
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		if n != v {
			return w.children(n)
		}
		call := receiverCall(v, w.parent, w.grand)
		if call == nil || !interfaceParameterType(v.Type()) {
			return true
		}
		calls = append(calls, call)
		return false
	}
	for _, stmt := range body {
		if w.visit(stmt) {
			return false
		}
	}
	slot := interfaceLocal{slots: []*ir.Name{x}}
	for _, call := range calls {
		slot.call(call, call.Fun.(*ir.SelectorExpr), nil)
	}
	return true
}

// Test the cases in source order. The default runs only if no other
// case matched, regardless of its position.
func concreteCase(sw *ir.SwitchStmt, t *types.Type) (*ir.CaseClause, bool) {
	var fallback *ir.CaseClause
	for _, cl := range sw.Cases {
		if len(cl.Init()) != 0 || len(cl.RTypes) != 0 {
			return nil, false
		}
		if len(cl.List) == 0 {
			fallback = cl
		}
		for _, n := range cl.List {
			if len(n.Init()) != 0 {
				return nil, false
			}
			if n.Op() == ir.ONIL {
				continue
			}
			if n.Op() != ir.OTYPE || n.Type().HasShape() {
				return nil, false
			}
			if types.Identical(t, n.Type()) || n.Type().IsInterface() && typecheck.Implements(t, n.Type()) {
				return cl, true
			}
		}
	}
	return fallback, true
}
