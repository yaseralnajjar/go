// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func optionalAssertion(fn *ir.Func, n ir.Node) *ir.TypeAssertExpr {
	as, ok := n.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Rhs) != 2 || !guardPair(fn, as, false) {
		return nil
	}
	test := guardedAssertion(fn, as)
	if test == nil || !test.Type().IsInterface() || test.Type().Sym() == nil || len(test.X.Init()) != 0 {
		return nil
	}
	return test
}

// OptionalReceiver identifies a possible interface call through a
// comma-ok binding. The unified reader uses it only to load a body.
func OptionalReceiver(fn *ir.Func, call *ir.CallExpr) ir.Node {
	sel, ok := call.Fun.(*ir.SelectorExpr)
	if !ok || call.Op() != ir.OCALLINTER || len(call.Args) != 1 || !call.Args[0].Type().IsInterface() {
		return nil
	}
	x, ok := sel.X.(*ir.Name)
	if !ok || x.Defn == nil || x.Curfn != fn || receiverCall(x, sel, call) == nil {
		return nil
	}
	if test := optionalAssertion(fn, x.Defn); test != nil && x.Defn.(*ir.AssignListStmt).Lhs[0] == x {
		return test.X
	}
	return nil
}

// OptionalTarget returns a method with an exact receiver. Never use
// the projected type hint to decide whether an assertion succeeds.
func OptionalTarget(call *ir.CallExpr, t *types.Type) *ir.Func {
	sel := call.Fun.(*ir.SelectorExpr)
	if t == nil || t.IsInterface() || t.HasShape() || !typecheck.Implements(t, sel.X.Type()) {
		return nil
	}
	g := interfaceGuard{call: call}
	return g.method(t)
}

// Establish a single dynamic type independently of the reader hints.
// A write anywhere on the copy chain invalidates this proof.
func immutableReceiver(x *ir.Name, writes func() *ir.ReassignOracle) *types.Type {
	chain := make(receiverOrigins)
	t := chain.lookup(x)
	if t != nil {
		for v := range chain {
			if writes().Reassigned(v) {
				return nil
			}
		}
	}
	return t
}

// A comma-ok test can be in the if initializer or earlier in an
// enclosing block. Its two names must be private to that decision.
// Test an optional trailing condition only on the successful edge.
type protocolDecision struct {
	branch   *ir.IfStmt
	binding  *ir.AssignListStmt
	rest     ir.Node
	receiver *ir.Name
	concrete *types.Type
	matches  bool
}

func inspectProtocol(fn *ir.Func, branch *ir.IfStmt, writes func() *ir.ReassignOracle) *protocolDecision {
	cond := branch.Cond
	var rest ir.Node
	if and, ok := cond.(*ir.LogicalExpr); ok && and.Op() == ir.OANDAND && len(and.Init()) == 0 {
		cond, rest = and.X, and.Y
	}
	success, ok := cond.(*ir.Name)
	if !ok || success.Curfn != fn {
		return nil
	}
	as, ok := success.Defn.(*ir.AssignListStmt)
	if !ok {
		return nil
	}
	test := optionalAssertion(fn, as)
	if test == nil || as.Lhs[1] != success || len(branch.Init()) != 0 && (len(branch.Init()) != 1 || branch.Init()[0] != as) {
		return nil
	}
	x, ok := test.X.(*ir.Name)
	if !ok || x.Curfn != fn {
		return nil
	}
	t := immutableReceiver(x, writes)
	if t == nil {
		return nil
	}
	outside := func(n ir.Node) bool {
		if n == success || n == as.Lhs[0] {
			return true
		}
		if c, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range c.Func.ClosureVars {
				if v.Canonical() == success || v.Canonical() == as.Lhs[0] {
					return true
				}
			}
		}
		return false
	}
	if anyWithHidden(rest, outside) {
		return nil
	}
	for _, op := range branch.Else {
		if anyWithHidden(op, outside) {
			return nil
		}
	}
	if len(branch.Init()) == 0 {
		var extra func(ir.Node) bool
		extra = func(n ir.Node) bool {
			return n != branch && n != as && (outside(n) || ir.DoChildrenWithHidden(n, extra))
		}
		if extra(fn) {
			return nil
		}
	}
	return &protocolDecision{branch, as, rest, x, t, typecheck.Implements(t, test.Type())}
}

func selectLocalProtocols(fn *ir.Func) {
	if !testsProtocol(fn) || ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		return
	}
	writes := indexOracle(fn)
	var plans []*protocolDecision
	// Only statements in ordinary lists can be removed. In particular
	// a binding inside a loop initializer is not a free-standing test.
	bindings := make(map[*ir.AssignListStmt]bool)
	visitStatements(fn, func(op ir.Node) {
		switch op := op.(type) {
		case *ir.AssignListStmt:
			if op.Def {
				bindings[op] = true
			}
		case *ir.IfStmt:
			if p := inspectProtocol(fn, op, writes); p != nil {
				plans = append(plans, p)
			}
		}
	})
	if len(plans) == 0 {
		return
	}
	var dead discardedLocals
	replacements := make(map[ir.Node]ir.Node)
	for _, p := range plans {
		b := p.branch
		if len(b.Init()) == 0 && !bindings[p.binding] || ir.Any(b, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE }) {
			continue
		}
		if p.matches && !bindOptionalCalls(b.Body, p.binding, p.receiver, p.concrete) {
			continue
		}
		ir.Visit(p.binding, dead.collect)
		if len(b.Init()) == 0 {
			replacements[p.binding] = typecheck.Stmt(ir.NewBlockStmt(p.binding.Pos(), nil))
		}
		if p.matches && p.rest != nil {
			b.SetInit(nil)
			b.Cond = p.rest
			continue
		}
		chosen, unused := b.Else, b.Body
		if p.matches {
			chosen, unused = unused, chosen
		} else if p.rest != nil {
			ir.Visit(p.rest, dead.collect)
		}
		ir.VisitList(unused, dead.collect)
		replacements[b] = typecheck.Stmt(ir.NewBlockStmt(b.Pos(), chosen))
	}
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		if r := replacements[n]; r != nil {
			return ir.Nodes{r}
		}
		return nil
	})
	dead.remove(fn)
}

func bindOptionalCalls(body ir.Nodes, as *ir.AssignListStmt, x *ir.Name, t *types.Type) bool {
	v := as.Lhs[0].(*ir.Name)
	var calls []*ir.CallExpr
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		if n == as.Lhs[1] || n.Op() == ir.OCLOSURE {
			return true
		}
		if n != v {
			return w.children(n)
		}
		call := receiverCall(v, w.parent, w.grand)
		if call == nil || len(call.Init()) != 0 || call.IsDDD || call.RType != nil {
			return true
		}
		if interfaceParameterType(v.Type()) {
			calls = append(calls, call)
			return false
		}
		pkg := typecheck.Target
		instance := pkg.OwnershipMethodCalls[call]
		method := pkg.OwnershipMethodOrigins[instance]
		if instance == nil || !pkg.OwnershipTemplates[method] || method != OptionalTarget(call, t) || !methodInstance(method, instance) {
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
	for _, call := range calls {
		call.SetOp(ir.OCALLFUNC)
		if interfaceParameterType(v.Type()) {
			sel := call.Fun.(*ir.SelectorExpr)
			call.Fun = typecheck.NewMethodExpr(sel.Pos(), t, sel.Selection.Sym)
		} else {
			call.Fun = typecheck.Target.OwnershipMethodCalls[call].Nname
		}
		call.Args = append(ir.Nodes{x}, call.Args...)
	}
	return true
}
