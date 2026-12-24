// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Record transfer templates expand into statements, so they need a
// binding before specialization. Preserve the edge that evaluates a
// mutating receiver. Ordinary calls retain their expression position.
func (methods recordMethods) errorOperand(slot *ir.Node) *ir.Node {
	for slot != nil && *slot != nil && len((*slot).Init()) == 0 {
		switch n := (*slot).(type) {
		case *ir.UnaryExpr:
			if n.Op() != ir.ONOT {
				return nil
			}
			slot = &n.X
		case *ir.BinaryExpr:
			if n.Op() != ir.OEQ && n.Op() != ir.ONE {
				return nil
			}
			x, y := &n.X, &n.Y
			if (*y).Op() == ir.OCALLFUNC {
				x, y = y, x
			}
			call, ok := (*x).(*ir.CallExpr)
			if !ok || call.Type() != types.ErrorType || !directErrorCall(call) || methods[errorTarget(call)].cost == 0 || len((*y).Init()) != 0 {
				return nil
			}
			if ir.IsNil(*y) {
				return x
			}
			if v, ok := (*y).(*ir.Name); ok && v.Class == ir.PEXTERN && v.Type() == types.ErrorType {
				return x
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

// A trailing error-producing call must run before the return commits
// any values. Bind it separately only when every preceding result is
// a stable read. Earlier calls and potentially trapping expressions
// must retain their original evaluation order.
func bindTrailingError(fn *ir.Func, ret *ir.ReturnStmt) ir.Nodes {
	n := len(ret.Results) - 1
	if n < 1 {
		return nil
	}
	call, _ := ret.Results[n].(*ir.CallExpr)
	if !directErrorCall(call) || call.Type() != types.ErrorType || messageCall(call) != nil {
		return nil
	}
	for _, v := range ret.Results[:n] {
		if len(v.Init()) != 0 || v.Op() != ir.ONAME && v.Op() != ir.OLITERAL || !plainResult(v.Type()) || !stableInput(v) {
			return nil
		}
	}
	return bindErrorOperand(fn, ret, &ret.Results[n])
}

// A comparison in an argument or tuple can be preceded by other
// calls. Plan the whole statement before extracting any of them. A
// logical operand is one unit here, then split on its original edges
// by bindErrorOperands.
func (methods recordMethods) stageErrorOperands(fn *ir.Func, stmt ir.Node) ir.Nodes {
	if !declarationsOnly(stmt.Init()) {
		return nil
	}
	if root := testOperand(stmt); logicalOperand(root) != nil || methods.errorOperand(root) != nil {
		return nil
	}
	var calls []*ir.CallExpr
	order := operandOrder{calls: &calls, records: methods}
	if call, ok := stmt.(*ir.CallExpr); ok {
		if !eagerCall(call) || !order.arguments(call) {
			return nil
		}
	} else if !order.collectScalarStatement(stmt) {
		return nil
	}
	if !slices.ContainsFunc(calls, func(c *ir.CallExpr) bool { return c.Type() == types.ErrorType }) {
		return nil
	}
	return append(stageSlots(fn, order.early, nil), stmt)
}

func (methods recordMethods) bindErrorOperands(fn *ir.Func) {
	if !ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCALLFUNC && n.Type() == types.ErrorType }) {
		return
	}
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		return methods.stageErrorOperands(fn, stmt)
	})
	// Split only expressions with a checked call operand. In particular,
	// a method that updates a field must not run on a bypass edge.
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if !declarationsOnly(stmt.Init()) {
			return nil
		}
		found := false
		root := logicalTerms(stmt, func(v *ir.Node) { found = found || methods.errorOperand(v) != nil })
		if !found {
			return nil
		}
		// Keep the predicates on their original edges when lowering
		// a guarded call. The rewrite visits the new body, but not
		// the replacement condition. A compound left operand still
		// needs the general lowering below.
		if branch, ok := stmt.(*ir.IfStmt); ok && root == &branch.Cond && len(branch.Else) == 0 {
			if cond, ok := branch.Cond.(*ir.LogicalExpr); ok && cond.Op() == ir.OANDAND && logicalOperand(&cond.X) == nil {
				inner := ir.NewIfStmt(branch.Pos(), cond.Y, branch.Body, nil)
				branch.Cond, branch.Body = cond.X, ir.Nodes{typecheck.Stmt(inner)}
				return ir.Nodes{branch}
			}
		}
		// The projected method has to bind this temporary in the
		// caller, so give it an explicit definition like other locals.
		pos := (*root).Pos()
		as := ir.NewAssignStmt(pos, nil, ir.NewBool(pos, false))
		result := bindOwnerSlot(fn, as, (*root).Type())
		body := ir.Nodes{as}
		storeLogical(&body, result, *root)
		typecheck.Stmts(body)
		*root = result
		return append(body, stmt)
	})
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if !declarationsOnly(stmt.Init()) {
			return nil
		}
		return bindErrorOperand(fn, stmt, methods.errorOperand(testOperand(stmt)))
	})
}

func bindErrorOperand(fn *ir.Func, stmt ir.Node, slot *ir.Node) ir.Nodes {
	if slot == nil {
		return nil
	}
	as := ir.NewAssignStmt((*slot).Pos(), nil, *slot)
	*slot = bindOwnerSlot(fn, as, types.ErrorType)
	return ir.Nodes{typecheck.Stmt(as), stmt}
}

// A nil or immutable sentinel operand has no effects. Check the
// comparison at its evaluation point, including on a loop backedge
// and inside the right operand of a short-circuit expression.
func (g *errorGuards) compareCall(v *ir.BinaryExpr) ir.Node {
	if len(v.Init()) != 0 || v.Op() != ir.OEQ && v.Op() != ir.ONE {
		return nil
	}
	x, y := v.X, v.Y
	if y.Op() == ir.OCALLFUNC {
		x, y = y, x
	}
	call, _ := x.(*ir.CallExpr)
	if call == nil || call.Type() != types.ErrorType || !directErrorCall(call) || len(y.Init()) != 0 {
		return nil
	}
	fn := errorTarget(call)
	if !g.changed[fn] {
		return nil
	}
	want, ok := errorTestTag(y)
	if !ok {
		return nil
	}
	// An errors.Is match against a non-nil target may need an
	// additional cause or an errno class, not just tag equality.
	if _, match := g.matches[v]; match && want != "" {
		return nil
	}
	if g.limited[fn] == ir.ErrorPresence && want != "" {
		reject(v, "presence-only error can only be compared to nil")
		return v
	}
	g.calls[call] = true
	ir.EditChildren(call, g.edit)
	pair := checkedErrorValues(g.fn, call)
	tag := ir.InitExpr(ir.TakeInit(pair[0]), pair[1])
	test := ir.NewBinaryExpr(v.Pos(), v.Op(), tag, ir.NewString(v.Pos(), want))
	return typecheck.Conv(typecheck.Expr(test), v.Type())
}

// Only the tag of a checked error pair is independently observable
// here. Check the entire tuple, including loans and failure cleanup.
func (c *checker) errorProjection(test *ir.BinaryExpr) bool {
	inner := resultCallInit(test.X)
	if inner == nil || !inner.Def || len(inner.Lhs) != 2 || len(inner.Rhs) != 1 || test.X.Type() != types.Types[types.TSTRING] ||
		!ir.IsConst(test.Y, constant.String) || len(test.Y.Init()) != 0 {
		return false
	}
	call, _ := inner.Rhs[0].(*ir.CallExpr)
	if !directErrorCall(call) || !typecheck.Target.OwnershipSummaries[errorTarget(call)].ErrorResult {
		return false
	}
	c.checkResultTemps(inner, ir.Nodes{inner.Lhs[0], test.X}, 1, nil)
	return true
}

// The frame audit reconstructs the exact two slots from the call. A
// projection may only read the identity, and only a static comparison
// operand may be evaluated beside it. Neither temporary can escape.
func verifiedErrorTest(fn *ir.Func, call *ir.CallExpr, inner *ir.AssignListStmt, holder, parent ir.Node) bool {
	test, ok := parent.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.OEQ && test.Op() != ir.ONE || test.X != holder || !ir.IsConst(test.Y, constant.String) || len(test.Y.Init()) != 0 {
		return false
	}
	sig := call.Fun.Type()
	if !inner.Def || len(inner.Lhs) != 2 || sig.NumResults() != 2 || call.Type() != sig.ResultsTuple() || !checkedErrorSignature(sig) {
		return false
	}
	return verifiedTempsAt(fn, sig.Results(), inner, ir.Nodes{inner.Lhs[0], holder}, 1)
}
