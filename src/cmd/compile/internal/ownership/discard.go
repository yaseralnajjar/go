// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A statement owns discarded results and immediate argument
// temporaries through the end of their last consuming expression.
// Give them a private scope so normal binding, unwind and drop checks
// apply on every exit.
func lowerTemporaryOwners(fn *ir.Func) []*ir.CallExpr {
	var factories []*ir.CallExpr
	lower := func(list *ir.Nodes) {
		var out ir.Nodes
		start := 0
		for i, stmt := range *list {
			var body ir.Nodes
			bind := func(call *ir.CallExpr) *ir.Name {
				if call.Type().IsPtr() {
					factories = append(factories, call)
				}
				as := ir.NewAssignStmt(call.Pos(), ir.BlankNode, call)
				local := bindOwnerSlot(fn, as, call.Type())
				body = append(body, typecheck.Stmt(as))
				return local
			}
			operand := valueOperand(stmt)
			discard := stmt
			if as, ok := stmt.(*ir.AssignStmt); ok && !as.Def && ir.IsBlank(as.X) && len(as.Init()) == 0 {
				discard = as.Y
			}
			if call := temporaryOwner(discard); call != nil {
				bind(call)
				operand = nil
			} else {
				stageOperands(stmt, operand, bind)
				if len(body) == 0 {
					continue
				}
				if operand == nil {
					body = append(body, stmt)
				} else {
					// Only the scalar value leaves the block. Keep a
					// declaration or return in its original scope.
					v := *operand
					tmp := typecheck.TempAt(v.Pos(), fn, v.Type())
					body = append(body, typecheck.Stmt(ir.NewAssignStmt(v.Pos(), tmp, v)))
					*operand = tmp
				}
			}
			out = append(out, (*list)[start:i]...)
			out = append(out, typecheck.Stmt(ir.NewBlockStmt(stmt.Pos(), body)))
			start = i + 1
			if operand != nil {
				out = append(out, stmt)
			}
		}
		if out != nil {
			*list = append(out, (*list)[start:]...)
		}
	}
	ir.Visit(fn, func(n ir.Node) { statementLists(n, lower) })
	return factories
}

// stageOperands visits the inputs that execute unconditionally at statement
// entry. A definition may have a single, side-effect-free declaration.
func stageOperands(stmt ir.Node, operand *ir.Node, bind func(*ir.CallExpr) *ir.Name) {
	if as, ok := stmt.(*ir.AssignStmt); ok && as.Def {
		x, ok := as.X.(*ir.Name)
		if !ok || x.Defn != as || x.Class != ir.PAUTO || !recordDecl(as, x) {
			return
		}
	} else if len(stmt.Init()) != 0 {
		return
	}
	v := stmt
	if operand != nil {
		v = *operand
		if v == nil || len(v.Init()) != 0 || v.Type() == nil || !scalar(v.Type()) {
			return
		}
	}
	stage := func(slot *ir.Node) bool {
		call := temporaryOwner(*slot)
		if call == nil {
			return false
		}
		*slot = bind(call)
		return true
	}
	switch n := v.(type) {
	case *ir.StarExpr:
		if n.Op() == ir.ODEREF {
			stage(&n.X)
		}
	case *ir.UnaryExpr:
		if (n.Op() == ir.OLEN || n.Op() == ir.OCAP) && (n.X.Type().IsSlice() || n.X.Type().IsString()) {
			stage(&n.X)
		}
	case *ir.IndexExpr:
		// Index evaluation and its bounds check stay inside the block.
		if n.Op() == ir.OINDEX && (n.X.Type().IsSlice() || n.X.Type().IsString()) {
			stage(&n.X)
		}
	case *ir.CallExpr:
		fn := directTarget(n)
		if fn == nil || n.GoDefer || n.IsDDD {
			return
		}
		sig := fn.Type()
		if sig.Recv() != nil || sig.HasShape() || sig.NumResults() > 1 || sig.NumResults() == 1 && !scalar(sig.Result(0).Type) {
			return
		}
		// Only stage a leading run. Crossing an earlier argument
		// could reverse visible side effects or delay its panic.
		for i := range n.Args {
			if !stage(&n.Args[i]) {
				break
			}
		}
	}
}

// Leave returned formals and borrowed views with their original owners.
// A pointer result with a provisional local fact is audited once all
// functions have final summaries.
func temporaryOwner(n ir.Node) *ir.CallExpr {
	call, ok := n.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || call.GoDefer || len(call.Init()) != 0 || call.Type() == nil {
		return nil
	}
	switch t := call.Type(); {
	case t.IsPtr():
		if freshPointerCall(call, true) {
			return call
		}
	case t.IsString():
		if ownsString(directTarget(call)) {
			return call
		}
	case t.IsSlice():
		if _, ok := fixedCallee(call); ok || cloneCallee(call) {
			return call
		}
	}
	return nil
}
