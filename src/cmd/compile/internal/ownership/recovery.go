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

// Keep both nodes until verification, even after the call targets a direct entry.
type recoverySites map[ir.Node]bool

// recoveryHandlers recognizes an unconditional, private deferred literal
// whose only observation of the panic is whether recover returned non-nil.
// Its guard is false on normal return. During unwinding only the innermost
// such guard succeeds. The literal cannot be called from another site.
//
// Simplify the guard before checking any function so the handler body gets
// the same ownership and call-graph checks as any other function.
func recoveryHandlers(funcs []*ir.Func, late map[*ir.CallExpr]int) recoverySites {
	var handlers recoverySites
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
			if !ok || len(lit.Init()) != 0 || len(lit.Func.Body) != 1 ||
				lit.Func.Type().NumParams() != 0 || lit.Func.Type().NumResults() != 0 {
				continue
			}
			guard, ok := lit.Func.Body[0].(*ir.IfStmt)
			if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 {
				continue
			}
			// Only the leading term executes on a normal exit. A remaining
			// conjunction still has to run in order during recovery.
			cond := &guard.Cond
			for (*cond).Op() == ir.OANDAND && len((*cond).Init()) == 0 {
				cond = &(*cond).(*ir.LogicalExpr).X
			}
			test, ok := (*cond).(*ir.BinaryExpr)
			if !ok || test.Op() != ir.ONE || len(test.Init()) != 0 || !ir.IsNil(test.Y) ||
				len(test.Y.Init()) != 0 || test.X.Op() != ir.ORECOVER || len(test.X.Init()) != 0 {
				continue
			}
			var snapshots int
			ir.WithFunc(fn, func() { snapshots = lowerFailingStore(fn, d, lit.Func) })
			if !bindRecoveryCaptures(fn, call, lit) {
				continue
			}
			if handlers == nil {
				handlers = make(recoverySites)
			}
			handlers[d], handlers[lit] = true, true
			late[call] = len(call.Args) - snapshots
			// Keep a statement even when the recovery body is empty.
			// A nil body denotes an external declaration to the backend.
			*cond = ir.NewBasicLit(test.Pos(), types.Types[types.TBOOL], constant.MakeBool(true))
		}
	}
	return handlers
}

// bindRecoveryCaptures turns each scalar capture into a borrow of the
// enclosing slot. A handler can run at several different exits. Passing
// addresses at those exits preserves writes by intervening defers without
// creating a closure object or cloning a closure body.
func bindRecoveryCaptures(host *ir.Func, call *ir.CallExpr, lit *ir.ClosureExpr) bool {
	fn := lit.Func
	if !fn.IsClosure() {
		return true
	}
	if host.Type().HasShape() || fn.ClosureParent != host {
		reject(lit, "recovery captures require a nongeneric enclosing frame")
		return false
	}
	if ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE }) {
		reject(lit, "capturing recovery handler cannot contain a nested function literal")
		return false
	}
	var owners map[*ir.Name]bool
	const invalid = "recovery handler may capture only integer or boolean slots or read-only local owners"
	for _, v := range fn.ClosureVars {
		x := v.Outer
		if x != nil && x.Curfn == host && x.Class == ir.PAUTO && !x.AutoTemp() && !x.Addrtaken() && pointer(x.Type()) {
			if owners == nil {
				owners = make(map[*ir.Name]bool)
			}
			owners[v] = true
			continue
		}
		if x == nil || x.Curfn != host || !scalar(x.Type()) || x.AutoTemp() ||
			x.Class != ir.PAUTO && x.Class != ir.PPARAM && x.Class != ir.PPARAMOUT {
			reject(v, invalid)
			return false
		}
	}

	if owners != nil && !readOnlyCaptures(fn, owners) {
		reject(lit, invalid)
		return false
	}
	for _, v := range fn.ClosureVars {
		if owners[v] {
			call.Args.Append(v.Outer)
		} else {
			call.Args.Append(ir.NewAddrExpr(call.Pos(), v.Outer))
		}
	}
	liftCaptures(fn)
	lit.SetType(fn.Type())
	return true
}

// liftCaptures turns the closure environment into leading pointer
// arguments. A scalar is borrowed by address. A pointer capture
// borrows the current pointee when the call executes.
func liftCaptures(fn *ir.Func) {
	params := make([]*types.Field, len(fn.ClosureVars))
	decls := make([]*ir.Name, len(params))
	bindings := make(map[*ir.Name]*ir.Name, len(params))
	for i, v := range fn.ClosureVars {
		t := v.Type()
		if !t.IsPtr() {
			t = types.NewPtr(t)
		}
		p := ir.NewNameAt(v.Pos(), typecheck.LookupNum(".capture", i), t)
		p.Class, p.Curfn = ir.PPARAM, fn
		decls[i] = p
		params[i] = types.NewField(p.Pos(), p.Sym(), p.Type())
		params[i].Nname = p
		bindings[v] = p
	}
	var rewrite func(ir.Node) ir.Node
	rewrite = func(n ir.Node) ir.Node {
		if v, ok := n.(*ir.Name); ok {
			if p := bindings[v]; p != nil {
				if v.Type().IsPtr() {
					return p
				}
				deref := ir.NewStarExpr(n.Pos(), p)
				deref.SetType(v.Type())
				deref.SetTypecheck(1)
				return deref
			}
			return n
		}
		ir.EditChildrenWithHidden(n, rewrite)
		return n
	}
	for _, stmt := range fn.Body {
		ir.EditChildrenWithHidden(stmt, rewrite)
	}
	fn.ClosureVars = nil
	fn.Dcl = append(decls, fn.Dcl...)
	params = append(params, fn.Type().Params()...)
	fn.Nname.SetType(types.NewSignature(nil, params, fn.Type().Results()))
}

// localPanic evaluates the payload exactly once before unwinding.
func (c *checker) localPanic(n *ir.UnaryExpr) ir.Node {
	conv, ok := n.X.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE || len(conv.Init()) != 0 || len(conv.X.Init()) != 0 ||
		!copyValue(conv.X.Type()) {
		reject(n, "recovered panic requires a scalar or static string")
		return n
	}
	body := ir.TakeInit(n)
	if !ir.IsConst(conv.X, constant.String) {
		// The value itself is unobservable, but evaluation can have effects.
		c.value(conv.X)
		body = append(body, typecheck.Stmt(ir.NewAssignStmt(n.Pos(), ir.BlankNode, conv.X)))
	}
	c.dead = true
	body = append(body, c.unwind(n)...)
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body))
}

// unwind exits one frame. Defers can still access the frame's owners and
// modify named results. Only read those results after the last defer.
func (c *checker) unwind(at ir.Node) ir.Nodes {
	owner := c.signals.owner(c.fn) && !c.canRecover
	if !owner && (!c.canRecover && c.signals[c.fn] == nil || !copyResults(c.fn.Type())) {
		reject(at, "panic requires a recovery handler and integer or boolean results")
		return nil
	}
	pos := at.Pos()
	body := c.deferredCalls(true)
	body = append(body, c.cleanup(pos, 0, nil)...)
	var results ir.Nodes
	if owner {
		results = ir.Nodes{ir.NewNilExpr(pos, c.fn.Type().Result(0).Type)}
	} else if c.signals.value(c.fn) {
		field := c.fn.Type().Result(0)
		var value ir.Node = ir.NewZero(pos, field.Type)
		if c.canRecover && field.Sym != nil && !field.Sym.IsBlank() {
			value = field.Nname.(*ir.Name)
		}
		results = ir.Nodes{value, ir.NewBool(pos, !c.canRecover)}
	} else if c.signals[c.fn] != nil {
		results = ir.Nodes{ir.NewBool(pos, !c.canRecover)}
	} else {
		for _, field := range c.fn.Type().Results() {
			if field.Sym == nil || field.Sym.IsBlank() {
				results = append(results, ir.NewZero(pos, field.Type))
			} else {
				results = append(results, field.Nname.(*ir.Name))
			}
		}
	}
	return append(body, typecheck.Stmt(ir.NewReturnStmt(pos, results)))
}
