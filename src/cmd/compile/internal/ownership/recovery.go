// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
)

// recoveryHandlers recognizes an unconditional, private deferred literal
// whose only observation of the panic is whether recover returned non-nil.
// Its guard is false on normal return. During unwinding only the innermost
// such guard succeeds. The literal cannot be called from another site.
//
// Simplify the guard before checking any function so the handler body gets
// the same ownership and call-graph checks as any other function.
func recoveryHandlers(funcs []*ir.Func) map[*ir.GoDeferStmt]bool {
	var handlers map[*ir.GoDeferStmt]bool
	for _, fn := range funcs {
		for _, stmt := range fn.Body {
			d, ok := stmt.(*ir.GoDeferStmt)
			if !ok || d.Op() != ir.ODEFER || d.DeferAt != nil || len(d.Init()) != 0 {
				continue
			}
			call, ok := d.Call.(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC || len(call.Args) != 0 || len(call.Init()) != 0 {
				continue
			}
			lit, ok := call.Fun.(*ir.ClosureExpr)
			if !ok || len(lit.Init()) != 0 || lit.Func.IsClosure() || len(lit.Func.Body) != 1 ||
				lit.Func.Type().NumParams() != 0 || lit.Func.Type().NumResults() != 0 {
				continue
			}
			guard, ok := lit.Func.Body[0].(*ir.IfStmt)
			if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 {
				continue
			}
			test, ok := guard.Cond.(*ir.BinaryExpr)
			if !ok || test.Op() != ir.ONE || len(test.Init()) != 0 || !ir.IsNil(test.Y) ||
				len(test.Y.Init()) != 0 || test.X.Op() != ir.ORECOVER || len(test.X.Init()) != 0 {
				continue
			}
			if handlers == nil {
				handlers = make(map[*ir.GoDeferStmt]bool)
			}
			handlers[d] = true
			// Keep a statement even when the recovery body is empty.
			// A nil body denotes an external declaration to the backend.
			guard.Cond = ir.NewBasicLit(test.Pos(), types.Types[types.TBOOL], constant.MakeBool(true))
		}
	}
	return handlers
}

// localPanic lowers only an explicit panic with a dominating recovery site.
// No panic may escape a checked call. An intervening deferred call therefore
// finishes before we proceed to the next one, even if it recovers internally.
func (c *checker) localPanic(n *ir.UnaryExpr) ir.Node {
	if c.fn.Type().NumResults() != 0 || !c.canRecover {
		reject(n, "panic requires an earlier unconditional recovery handler in the same resultless function")
		return n
	}
	conv, ok := n.X.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE || len(conv.Init()) != 0 || len(conv.X.Init()) != 0 ||
		!scalar(conv.X.Type()) && !ir.IsConst(conv.X, constant.String) {
		reject(n, "recovered panic requires a scalar or constant string")
		return n
	}
	body := ir.TakeInit(n)
	if scalar(conv.X.Type()) {
		// The value itself is unobservable, but evaluation can have effects.
		c.value(conv.X)
		body = append(body, typecheck.Stmt(ir.NewAssignStmt(n.Pos(), ir.BlankNode, conv.X)))
	}
	c.dead = true
	body = append(body, c.deferredCalls(true)...)
	body = append(body, c.cleanup(n.Pos(), 0, nil)...)
	body = append(body, ir.NewReturnStmt(n.Pos(), nil))
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body))
}
