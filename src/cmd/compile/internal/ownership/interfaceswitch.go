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

// assertionSource recognizes v, ok := x.(T) for a concrete T. Verify both
// assignments from the unified reader before replacing either one.
func assertionSource(as *ir.AssignListStmt) *ir.Name {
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
	return x
}

// Keep both declarations. A failed test produces the zero value, even
// when the two types have identical representations.
func selectAssertion(as *ir.AssignListStmt, slot *ir.Name, dead *discardedLocals) {
	t := as.Lhs[0].Type()
	match := slot != nil && types.IdenticalStrict(t, slot.Type())
	var value ir.Node = slot
	if !match {
		value = typecheck.Expr(ir.NewZero(as.Pos(), t))
	}
	success := ir.NewBool(as.Pos(), match)
	success.SetType(as.Lhs[1].Type())
	ir.Visit(as.Rhs[0], dead.collect)
	as.Rhs = ir.Nodes{value, success}
}

// The tag and slots are private to this binding. A successful test
// copies the current value. An inactive slot may still hold an older
// value and must never supply the result of a failed assertion.
func (v *interfaceLocal) assertion(as *ir.AssignListStmt, dead *discardedLocals) ir.Node {
	if v.tag == nil {
		selectAssertion(as, v.slots[0], dead)
		return as
	}
	selectAssertion(as, nil, dead)
	i := v.slot(as.Lhs[0].Type())
	if i < 0 || !types.IdenticalStrict(as.Lhs[0].Type(), v.slots[i].Type()) {
		return as
	}
	pos := as.Pos()
	test := typecheck.Expr(ir.NewBinaryExpr(pos, ir.OEQ, v.tag, ir.NewInt(pos, int64(i+1))))
	test.SetType(as.Lhs[1].Type())
	as.Rhs[1] = test
	store := ir.NewAssignStmt(pos, as.Lhs[0], v.slots[i])
	take := ir.NewIfStmt(pos, as.Lhs[1], ir.Nodes{store}, nil)
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{as, take}))
}

// Every actual argument was verified before the signature changed.
// The parameter now has a single dynamic type, even for a typed nil.
// Keep the switch and its initializer so break and label targets retain
// their meaning. The selected case is an ordinary unconditional case.
func (plan *interfacePlan) selectTypeTests(fn *ir.Func) {
	var dead discardedLocals
	ir.VisitList(fn.Body, func(n ir.Node) {
		if as, ok := n.(*ir.AssignListStmt); ok {
			if p := plan.formals[assertionSource(as)]; p != nil {
				selectAssertion(as, p.name, &dead)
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
		slot := interfaceLocal{slots: []*ir.Name{p.name}}
		slot.selectCases(fn, sw, tag, &dead)
	})
	dead.remove(fn)
}

// Classify every possible receiver using the original case order.
// A single type needs no runtime test. With multiple types, switch on
// the saved tag and keep the original case bodies and break targets.
func (v *interfaceLocal) selectCases(fn *ir.Func, sw *ir.SwitchStmt, tag *ir.TypeSwitchGuard, dead *discardedLocals) {
	if len(sw.Compiled) != 0 || len(tag.Init()) != 0 {
		reject(sw, "type switch requires a direct local binding")
		return
	}
	matches := make(map[*ir.CaseClause][]int)
	for i, x := range v.slots {
		cl, ok := concreteCase(sw, x.Type())
		if !ok {
			reject(sw, "type switch requires static case types")
			return
		}
		if cl != nil {
			matches[cl] = append(matches[cl], i)
		}
	}
	sw.Tag = nil
	if v.tag != nil {
		sw.Tag = v.tag
	}
	var live []*ir.CaseClause
	for _, cl := range sw.Cases {
		ids := matches[cl]
		if len(ids) == 0 {
			ir.Visit(cl, dead.collect)
			continue
		}
		if name := cl.Var; name != nil {
			if name.Curfn != fn || name.Class != ir.PAUTO || name.Defn != tag || name.Addrtaken() || name.IsClosureVar() || ir.Any(cl, func(n ir.Node) bool {
				lit, ok := n.(*ir.ClosureExpr)
				return ok && capturesLocal(lit.Func, name)
			}) {
				reject(name, "type switch needs a local case binding")
				return
			}
			x := v.slots[ids[0]]
			if name.Type().IsInterface() {
				// One method target is only valid when a unique slot reaches
				// the clause. A common default may leave the binding unused.
				if len(ids) > 1 {
					x = nil
				} else if v.name != nil && !x.Type().IsPtr() {
					// A case variable retains the value at switch entry.
					// Reassigning the interface may replace the same slot.
					snapshot, bind := bindValue(fn, name.Pos(), x)
					cl.Body = append(ir.Nodes{bind}, cl.Body...)
					x = snapshot
				}
				if !caseMethods(cl.Body, name, x) {
					reject(name, "type switch interface binding requires a unique method target")
					return
				}
				dead.Add(name)
			} else if len(ids) != 1 || !types.IdenticalStrict(name.Type(), x.Type()) {
				reject(name, "type switch binding does not match the argument type")
				return
			} else {
				as := ir.NewAssignStmt(name.Pos(), name, x)
				as.Def = true
				name.Defn = as
				as.PtrInit().Append(ir.NewDecl(name.Pos(), ir.ODCL, name))
				cl.Body = append(ir.Nodes{typecheck.Stmt(as)}, cl.Body...)
			}
			cl.Var = nil
		}
		cl.List = nil
		if v.tag != nil {
			for _, i := range ids {
				key := ir.NewInt(cl.Pos(), int64(i+1))
				key.SetType(v.tag.Type())
				cl.List = append(cl.List, key)
			}
		}
		live = append(live, cl)
	}
	sw.Cases = live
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
		if x == nil || call == nil || !interfaceParameterType(v.Type()) {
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
