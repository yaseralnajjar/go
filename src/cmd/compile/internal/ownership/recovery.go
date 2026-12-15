// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
	"slices"
)

// Keep both nodes until verification, even after the call targets a direct entry.
type recoverySites map[ir.Node]bool

// recoveryHandlers recognizes an unconditional, private deferred literal
// whose only observation of the panic is whether recover returned non-nil.
// Only the innermost handler sees a panic. Every handler can still
// observe normal return, including after another handler recovered.
// The literal cannot be called from another site.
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
			if !ok || call.Op() != ir.OCALLFUNC || call.IsDDD || len(call.Init()) != 0 {
				continue
			}
			lit, ok := call.Fun.(*ir.ClosureExpr)
			if !ok || len(lit.Init()) != 0 || len(lit.Func.Body) == 0 ||
				!recoveryArguments(fn, lit.Func.Type(), call.Args) {
				continue
			}
			cond, report := recoveryCondition(lit.Func)
			if cond == nil && !report {
				continue
			}
			snapshots := len(call.Args)
			ir.WithFunc(fn, func() { snapshots += lowerTerminalStore(fn, d, lit.Func, cond) })
			if !bindRecoveryCaptures(fn, call, lit) {
				continue
			}
			if handlers == nil {
				handlers = make(recoverySites)
			}
			handlers[d], handlers[lit] = true, true
			if report {
				addRecoveryStatus(lit, call, cond)
			} else {
				// Only a pending panic can run this handler.
				*cond = ir.NewBasicLit((*cond).Pos(), types.Types[types.TBOOL], constant.MakeBool(true))
			}
			late[call] = len(call.Args) - snapshots
		}
	}
	return handlers
}

// The handler is not registered until evaluation of every explicit
// argument succeeds. Only snapshot scalar literals and local slots
// here, so a failure cannot reach its own handler.
func recoveryArguments(host *ir.Func, sig *types.Type, args ir.Nodes) bool {
	if sig.IsVariadic() || sig.NumResults() != 0 || sig.NumParams() != len(args) {
		return false
	}
	for i, arg := range args {
		if len(arg.Init()) != 0 || !scalar(arg.Type()) || !types.Identical(arg.Type(), sig.Param(i).Type) {
			return false
		}
		if arg.Op() == ir.OLITERAL {
			continue
		}
		x, ok := arg.(*ir.Name)
		if !ok || x.Curfn != host || x.IsClosureVar() || x.Class != ir.PAUTO && x.Class != ir.PPARAM && x.Class != ir.PPARAMOUT {
			return false
		}
	}
	return true
}

// bindRecoveryCaptures turns each pointer-free capture into a borrow of the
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
	const invalid = "recovery handler may capture only scalar slots, small pointer-free aggregates or read-only local owners"
	for _, v := range fn.ClosureVars {
		x := v.Outer
		if x != nil && x.Curfn == host && x.Class == ir.PAUTO && !x.AutoTemp() && !x.Addrtaken() && pointer(x.Type()) {
			if owners == nil {
				owners = make(map[*ir.Name]bool)
			}
			owners[v] = true
			continue
		}
		if x == nil || x.Curfn != host || !plainResult(x.Type()) || x.AutoTemp() ||
			x.Class != ir.PAUTO && x.Class != ir.PPARAM && x.Class != ir.PPARAMOUT {
			reject(v, invalid)
			return false
		}
	}

	if owners != nil && !readOnlyCaptures(fn, owners) {
		reject(lit, invalid)
		return false
	}
	args := make(ir.Nodes, 0, len(fn.ClosureVars)+len(call.Args))
	for _, v := range fn.ClosureVars {
		if owners[v] {
			args.Append(v.Outer)
		} else {
			args.Append(ir.NewAddrExpr(call.Pos(), v.Outer))
		}
	}
	call.Args = append(args, call.Args...)
	liftCaptures(fn)
	lit.SetType(fn.Type())
	return true
}

// liftCaptures turns the closure environment into leading pointer
// arguments. A pointer-free value is borrowed by address. A pointer capture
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
		reject(at, "panic requires a recovery handler and copyable results")
		return nil
	}
	pos := at.Pos()
	body := c.deferredCalls(true)
	body = append(body, c.cleanup(pos, 0, nil)...)
	var results ir.Nodes
	if owner {
		results = ir.Nodes{ir.NewNilExpr(pos, c.fn.Type().Result(0).Type)}
	} else {
		results = c.currentResults(pos, c.canRecover)
		if c.signals[c.fn] != nil {
			results = append(results, ir.NewBool(pos, !c.canRecover))
		}
	}
	return append(body, typecheck.Stmt(ir.NewReturnStmt(pos, results)))
}

// Find the unconditional nil test at handler entry. A short declaration
// can be eliminated only if the comparison is the sole use of its result.
// The returned flag says whether the body can do work on a normal exit.
// A handler that discards the payload has no comparison to rewrite but
// still runs on both paths.
func recoveryCondition(fn *ir.Func) (*ir.Node, bool) {
	body := fn.Body
	if discardsRecovery(body[0]) {
		fn.Body = body[1:]
		if len(fn.Body) == 0 {
			ret := ir.NewReturnStmt(body[0].Pos(), nil)
			ret.SetTypecheck(1)
			fn.Body = ir.Nodes{ret}
		}
		return nil, true
	}
	var init ir.Nodes
	if len(body) > 1 && body[0].Op() == ir.OAS {
		init, body = body[:1], body[1:]
	}
	guard, ok := body[0].(*ir.IfStmt)
	if !ok {
		return nil, false
	}
	if len(guard.Init()) != 0 {
		if len(init) != 0 {
			return nil, false
		}
		init = guard.Init()
	}
	cond := &guard.Cond
	report := len(body) > 1 || len(guard.Else) != 0
	for len((*cond).Init()) == 0 && ((*cond).Op() == ir.OANDAND || (*cond).Op() == ir.OOROR) {
		report = report || (*cond).Op() == ir.OOROR
		cond = &(*cond).(*ir.LogicalExpr).X
	}
	test, ok := (*cond).(*ir.BinaryExpr)
	if !ok || test.Op() != ir.ONE && test.Op() != ir.OEQ || len(test.Init()) != 0 || len(test.X.Init()) != 0 || len(test.Y.Init()) != 0 {
		return nil, false
	}
	value, zero := test.X, test.Y
	if ir.IsNil(value) {
		value, zero = zero, value
	}
	if !ir.IsNil(zero) {
		return nil, false
	}
	report = report || test.Op() == ir.OEQ
	if len(init) == 0 {
		if value.Op() != ir.ORECOVER {
			return nil, false
		}
		return cond, report
	}
	if len(init) != 1 {
		return nil, false
	}
	as, ok := init[0].(*ir.AssignStmt)
	x, named := value.(*ir.Name)
	if !ok || !named || !as.Def || as.X != x || as.Y == nil || as.Y.Op() != ir.ORECOVER || len(as.Y.Init()) != 0 ||
		x.Curfn != fn || x.Class != ir.PAUTO || x.Defn != as || x.Addrtaken() || x.IsClosureVar() || len(as.Init()) != 1 {
		return nil, false
	}
	decl, ok := as.Init()[0].(*ir.Decl)
	if !ok || decl.Op() != ir.ODCL || decl.X != x || len(decl.Init()) != 0 {
		return nil, false
	}
	uses := 0
	ir.Visit(fn, func(n ir.Node) {
		if n == x {
			uses++
		}
	})
	// The declaration, initialization and nil comparison are the only
	// possible mentions. Count the declaration as represented by the IR.
	if uses != 3 {
		return nil, false
	}
	guard.SetInit(nil)
	fn.Body = body
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(v *ir.Name) bool { return v == x })
	return cond, report
}

// A bare recover or a discard assignment is unconditional. Do not
// remove any initializer, conversion, or other evaluation with it.
func discardsRecovery(n ir.Node) bool {
	if as, ok := n.(*ir.AssignStmt); ok {
		if as.Def || len(as.Init()) != 0 || !ir.IsBlank(as.X) || as.Y == nil {
			return false
		}
		n = as.Y
	}
	return n.Op() == ir.ORECOVER && len(n.Init()) == 0
}

// The first argument is supplied at exit, after every later defer.
// No interface or pointer to the panicking frame crosses this boundary.
func addRecoveryStatus(lit *ir.ClosureExpr, call *ir.CallExpr, cond *ir.Node) {
	fn := lit.Func
	pos := lit.Pos()
	typ := types.Types[types.TBOOL]
	name := ir.NewNameAt(pos, typecheck.Lookup(".panicking"), typ)
	name.Class, name.Curfn = ir.PPARAM, fn
	param := types.NewField(pos, name.Sym(), typ)
	param.Nname = name
	fn.Dcl = append([]*ir.Name{name}, fn.Dcl...)
	params := append([]*types.Field{param}, fn.Type().Params()...)
	fn.Nname.SetType(types.NewSignature(nil, params, nil))
	lit.SetType(fn.Type())
	call.Args = append(ir.Nodes{ir.NewBasicLit(pos, typ, constant.MakeBool(false))}, call.Args...)
	if cond == nil {
		return
	}
	if (*cond).Op() == ir.OEQ {
		not := ir.NewUnaryExpr(pos, ir.ONOT, name)
		not.SetType(typ)
		not.SetTypecheck(1)
		*cond = not
	} else {
		*cond = name
	}
}

func recoveryStatus(fn *ir.Func) bool {
	if fn == nil || fn.Type().NumParams() == 0 {
		return false
	}
	p := fn.Type().Param(0)
	return p.Type == types.Types[types.TBOOL] && p.Sym != nil && p.Sym.Name == ".panicking"
}
