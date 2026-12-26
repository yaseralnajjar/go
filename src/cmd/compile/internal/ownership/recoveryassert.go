// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A comma-ok assertion consumes the panic even if the assertion fails.
// Preserve the distinction between the pending bit and the dynamic type
// test. A recovered interface never escapes into the handler.
type recoveryAssertion struct {
	target   *types.Type
	slot     *ir.Node
	messages map[ir.Node]bool
}

func runtimeErrorType(t *types.Type) bool {
	s := t.Sym()
	return t.IsInterface() && s != nil && s.Pkg != nil && s.Pkg.Path == "runtime" && s.Name == "Error"
}

func assertedRecovery(fn *ir.Func) *recoveryAssertion {
	slot := &fn.Body[0]
	guard, _ := (*slot).(*ir.IfStmt)
	if guard != nil {
		if len(guard.Init()) != 1 {
			return nil
		}
		slot = &guard.Init()[0]
	}
	as, ok := (*slot).(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || !as.Def || len(as.Lhs) != 2 || len(as.Rhs) != 2 {
		return nil
	}
	flag, ok := as.Lhs[1].(*ir.Name)
	if !ok || flag.Type() != types.Types[types.TBOOL] || flag.Class != ir.PAUTO || flag.Curfn != fn || flag.Defn != as || flag.Addrtaken() || flag.IsClosureVar() {
		return nil
	}
	if ir.IsBlank(as.Lhs[0]) {
		if len(as.Init()) != 1 {
			return nil
		}
		decl, ok := as.Init()[0].(*ir.Decl)
		if !ok || decl.X != flag || len(decl.Init()) != 0 {
			return nil
		}
	} else if !guardPair(fn, as, false) {
		return nil
	}
	test := guardedAssertion(fn, as)
	if test == nil || test.X.Op() != ir.ORECOVER || len(test.X.Init()) != 0 {
		return nil
	}
	a := &recoveryAssertion{target: test.Type(), slot: slot}
	if ir.IsBlank(as.Lhs[0]) {
		return a
	}
	// An Error call is safe to project only inside the successful arm.
	// The declaration in the if initializer scopes the binding to this
	// statement. Check both arms, including hidden uses and captures.
	if guard == nil || guard.Cond != flag || a.target != types.ErrorType && !runtimeErrorType(a.target) {
		return nil
	}
	value := as.Lhs[0]
	success := true
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		if n == value || n.Op() == ir.OCLOSURE {
			return true
		}
		if c, ok := n.(*ir.CallExpr); success && ok && c.Op() == ir.OCALLINTER && len(c.Init()) == 0 && !c.GoDefer && !c.IsDDD && c.DeferAt == nil && c.RType == nil && len(c.Args) == 0 && len(c.KeepAlive) == 0 && c.Type() == types.Types[types.TSTRING] {
			if sel, ok := c.Fun.(*ir.SelectorExpr); ok && sel.Op() == ir.ODOTINTER && sel.X == value && sel.Selection != nil && sel.Sel.Name == "Error" && len(sel.Init()) == 0 {
				if a.messages == nil {
					a.messages = make(map[ir.Node]bool)
				}
				a.messages[c] = true
				return false
			}
		}
		return ir.DoChildrenWithHidden(n, invalid)
	}
	for _, stmt := range guard.Body {
		if invalid(stmt) {
			return nil
		}
	}
	success = false
	for _, stmt := range guard.Else {
		if invalid(stmt) {
			return nil
		}
	}
	return a
}

// Replace the assertion with an ordinary boolean definition. Only the
// compiler supplies the match and message, after checking all incoming
// exceptional edges. The zero arguments describe the normal return.
func (a *recoveryAssertion) lower(lit *ir.ClosureExpr, call *ir.CallExpr) {
	fn := lit.Func
	if len(a.messages) != 0 {
		text := recoveryParam(lit, call, ".message", ir.NewBasicLit(lit.Pos(), types.Types[types.TSTRING], constant.MakeString("")))
		var rewrite func(ir.Node) ir.Node
		rewrite = func(n ir.Node) ir.Node {
			if a.messages[n] {
				return text
			}
			ir.EditChildrenWithHidden(n, rewrite)
			return n
		}
		rewrite(fn.Body[0])
	}
	match := recoveryBit(lit, call, ".matches")
	pending := recoveryBit(lit, call, ".panicking")
	as := (*a.slot).(*ir.AssignListStmt)
	flag := as.Lhs[1].(*ir.Name)
	ok := ir.NewLogicalExpr(as.Pos(), ir.OANDAND, pending, match)
	ok.SetType(flag.Type())
	ok.SetTypecheck(1)
	set := ir.NewAssignStmt(as.Pos(), flag, ok)
	set.SetTypecheck(1)
	set.Def = true
	set.SetInit(as.Init()[len(as.Init())-1:])
	flag.Defn = set
	var dead discardedLocals
	ir.Visit(as.Rhs[0], dead.collect)
	if !ir.IsBlank(as.Lhs[0]) {
		dead.Add(as.Lhs[0].(*ir.Name))
	}
	dead.remove(fn)
	*a.slot = set
}
