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

// A synchronous helper may prefer an optional method:
//
//	if v, ok := x.(I); ok { return v.Method(args...) }
//
// The type of x is fixed at specialization, even for a typed nil.
// The assertion neither copies a new owner nor changes the receiver.
// Check the exact two assignments that noder uses for the assertion.
// A conversion, initializer or extra use must not disappear.
type interfaceGuard struct {
	test    *ir.TypeAssertExpr
	call    *ir.CallExpr
	param   *interfaceParam
	forward *ir.Name
}

// A sequence of leading guards is ordered. Only the first successful
// assertion can supply the result. A failed assertion has no effects.
func (plan *interfacePlan) findGuards(fn *ir.Func) {
	for _, stmt := range fn.Body {
		g := plan.guard(fn, stmt)
		if g == nil {
			break
		}
		if plan.guards == nil {
			plan.guards = make(map[*ir.Func][]*interfaceGuard)
		}
		plan.guards[fn] = append(plan.guards[fn], g)
	}
}

func (plan *interfacePlan) guard(fn *ir.Func, stmt ir.Node) *interfaceGuard {
	branch, ok := stmt.(*ir.IfStmt)
	if !ok || len(branch.Init()) != 1 || len(branch.Body) != 1 || len(branch.Else) != 0 {
		return nil
	}
	as, ok := branch.Init()[0].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Rhs) != 2 || !guardPair(fn, as, false) || branch.Cond != as.Lhs[1] {
		return nil
	}
	test := guardedAssertion(fn, as)
	if test == nil || !test.Type().IsInterface() {
		return nil
	}
	source, _ := test.X.(*ir.Name)
	p := plan.formals[source]
	if p == nil || p.name.Curfn != fn {
		return nil
	}
	ret, ok := branch.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) == 0 {
		return nil
	}
	var call *ir.CallExpr
	if len(ret.Results) == 1 {
		call, _ = ret.Results[0].(*ir.CallExpr)
	} else if assign := resultCallInit(ret.Results[0]); assign != nil && len(assign.Rhs) == 1 {
		call, _ = assign.Rhs[0].(*ir.CallExpr)
	}
	if call == nil || call.Op() != ir.OCALLINTER || call.GoDefer || call.IsDDD || call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Init()) != 0 {
		return nil
	}
	sel, ok := call.Fun.(*ir.SelectorExpr)
	if !ok || sel.Op() != ir.ODOTINTER || len(sel.Init()) != 0 || sel.Selection == nil || sel.X != as.Lhs[0] {
		return nil
	}
	// The two names are scoped to the guard. Only the direct receiver
	// may appear in the body, including the call's hidden operands.
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		if n == sel {
			return false
		}
		if n == as.Lhs[0] || n == as.Lhs[1] || n.Op() == ir.OCLOSURE {
			return true
		}
		return ir.DoChildrenWithHidden(n, invalid)
	}
	if invalid(ret) {
		return nil
	}
	g := &interfaceGuard{test: test, call: call, param: p}
	if !interfaceParameterType(test.Type()) {
		// A forwarding method such as WriterTo.WriteTo may need
		// another interface. Keep its argument visible until the
		// concrete method set proves this path unreachable.
		if test.Type().Sym() == nil || len(call.Args) != 1 || !call.Args[0].Type().IsInterface() {
			return nil
		}
		x, _ := call.Args[0].(*ir.Name)
		if plan.formals[x] == nil || x.Curfn != fn {
			return nil
		}
		g.forward = x
	}
	return g
}

// guardedAssertion recovers the comma-ok assertion from the nested
// assignments emitted by the unified reader. The caller checks the
// outer declaration, condition and every use of its two bindings.
func guardedAssertion(fn *ir.Func, as *ir.AssignListStmt) *ir.TypeAssertExpr {
	holder, ok := as.Rhs[0].(*ir.ConvExpr)
	if !ok || holder.Op() != ir.OCONVNOP || holder.Type() != holder.X.Type() || len(holder.Init()) != 1 {
		return nil
	}
	inner, ok := holder.Init()[0].(*ir.AssignListStmt)
	if !ok || inner.Op() != ir.OAS2DOTTYPE || !guardPair(fn, inner, true) || len(inner.Rhs) != 1 || inner.Lhs[0] != holder.X || inner.Lhs[1] != as.Rhs[1] {
		return nil
	}
	test, ok := inner.Rhs[0].(*ir.TypeAssertExpr)
	if !ok || test.Op() != ir.ODOTTYPE2 || test.ITab != nil || test.Descriptor != nil || test.UseNilPanic || len(test.Init()) != 0 ||
		test.Type().HasShape() || test.Type().IsFullyInstantiated() || test.Type() != holder.Type() || !types.Identical(test.Type(), as.Lhs[0].Type()) {
		return nil
	}
	return test
}

func guardPair(fn *ir.Func, as *ir.AssignListStmt, temp bool) bool {
	if !as.Def || len(as.Lhs) != 2 || len(as.Init()) != 2 || as.Lhs[0] == as.Lhs[1] || !as.Lhs[1].Type().IsBoolean() {
		return false
	}
	for i, v := range as.Lhs {
		x, ok := v.(*ir.Name)
		d, decl := as.Init()[i].(*ir.Decl)
		if !ok || !decl || d.X != x || len(d.Init()) != 0 || x.Class != ir.PAUTO || x.Defn != as ||
			x.Curfn != fn || x.AutoTemp() != temp || x.Addrtaken() || x.IsClosureVar() {
			return false
		}
	}
	return true
}

func (plan *interfacePlan) selectGuards(fn *ir.Func) bool {
	guards := plan.guards[fn]
	if len(guards) == 0 {
		return true
	}
	dead := make(map[*ir.Name]bool)
	drop := func(stmts ir.Nodes) {
		ir.VisitList(stmts, func(n ir.Node) {
			if d, ok := n.(*ir.Decl); ok {
				dead[d.X] = true
			}
		})
	}
	for _, g := range guards {
		branch := fn.Body[0].(*ir.IfStmt)
		drop(branch.Init())
		if !typecheck.Implements(g.param.concrete, g.test.Type()) {
			drop(branch.Body)
			fn.Body = fn.Body[1:]
			continue
		}
		if g.forward != nil {
			pkg := typecheck.Target
			instance := pkg.OwnershipMethodCalls[g.call]
			method := pkg.OwnershipMethodOrigins[instance]
			if !pkg.OwnershipTemplates[method] || method != g.method(g.param.concrete) || !methodInstance(method, instance) {
				reject(g.call, "optional method requires a checked receiver and interface argument")
				return false
			}
			g.call.SetOp(ir.OCALLFUNC)
			g.call.Fun = instance.Nname
			g.call.Args = ir.Nodes{g.param.name, g.forward}
			entry := plan.entries[instance]
			entry.calls = append(entry.calls, g.call)
		} else {
			g.param.methods = append(g.param.methods, g.call)
		}
		drop(fn.Body[1:])
		fn.Body = branch.Body
		break
	}
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return x.Class == ir.PAUTO && dead[x] })
	return true
}

// OptionalMethod returns a candidate for the unified reader. The bindings
// here only decide which bodies to materialize. selectGuards repeats the
// ordered tests on the independently inferred parameter types.
func OptionalMethod(fn *ir.Func, bindings map[*ir.Name]*types.Type) (*ir.CallExpr, *ir.Func, *types.Type) {
	if len(fn.Body) == 0 || fn.Body[0].Op() != ir.OIF {
		return nil, nil, nil
	}
	plan := interfacePlan{formals: make(map[*ir.Name]*interfaceParam)}
	for _, f := range fn.Type().Params() {
		if x, ok := f.Nname.(*ir.Name); ok && x != nil && f.Type.IsInterface() {
			plan.formals[x] = &interfaceParam{name: x}
		}
	}
	plan.findGuards(fn)
	for _, g := range plan.guards[fn] {
		t := bindings[g.param.name]
		if t == nil {
			return nil, nil, nil
		}
		if !typecheck.Implements(t, g.test.Type()) {
			continue
		}
		if g.forward == nil || bindings[g.forward] == nil {
			return nil, nil, nil
		}
		m := g.method(t)
		if m != nil && (typecheck.Target.OwnershipTemplates[m] || MethodTemplateBody(m)) {
			return g.call, m, bindings[g.forward]
		}
		return nil, nil, nil
	}
	return nil, nil, nil
}

func (g *interfaceGuard) method(t *types.Type) *ir.Func {
	sel := g.call.Fun.(*ir.SelectorExpr)
	name := ir.MethodExprName(typecheck.NewMethodExpr(sel.Pos(), t, sel.Selection.Sym))
	if name == nil || name.Func == nil || !methodTemplateSignature(name.Func) || !types.Identical(name.Func.Type().Recv().Type, t) {
		return nil
	}
	return name.Func
}

func methodInstance(method, instance *ir.Func) bool {
	if method == nil || instance == nil || !concreteBody(instance) {
		return false
	}
	s, t := method.Type(), instance.Type()
	if t.IsVariadic() || len(s.RecvParams()) != t.NumParams() || s.NumResults() != t.NumResults() {
		return false
	}
	for i, f := range s.RecvParams() {
		if !types.Identical(f.Type, t.Param(i).Type) {
			return false
		}
	}
	for i, f := range s.Results() {
		if !types.Identical(f.Type, t.Result(i).Type) {
			return false
		}
	}
	return true
}
