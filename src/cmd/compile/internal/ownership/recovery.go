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

// Retain the original defer and literal until verification. Neither
// may remain after conversion to direct calls. Each dynamic panic bit
// must end at an unconditional handler or a checked failure return.
// A non-nil group value identifies the function forwarding the panic.
type recoverySites struct {
	source  map[ir.Node]bool
	entries map[*ir.Func]bool
	groups  map[*ir.BlockStmt]*ir.Func
}

// Only an unconditional recovery handler protects subsequent statements.
// A conditional handler may recover first. Its registration bit
// determines whether the earlier handler or caller observes the panic.
// Never treat a conditional registration as proof of protection.
func recoveryHandlers(funcs []*ir.Func, late map[*ir.CallExpr]int) recoverySites {
	handlers := recoverySites{
		source:  make(map[ir.Node]bool),
		entries: make(map[*ir.Func]bool),
		groups:  make(map[*ir.BlockStmt]*ir.Func),
	}
	for _, fn := range funcs {
		for _, stmt := range fn.Body {
			if !handlers.register(fn, stmt, late) {
				handlers.conditional(fn, stmt, late)
			}
		}
	}
	return handlers
}

// A conditional site runs at most once. Range and ordinary loops need
// independent registration storage for each iteration.
func (handlers recoverySites) conditional(fn *ir.Func, stmt ir.Node, late map[*ir.CallExpr]int) {
	scan := func(body ir.Nodes) {
		for _, n := range body {
			if !handlers.register(fn, n, late) {
				handlers.conditional(fn, n, late)
			}
		}
	}
	switch n := stmt.(type) {
	case *ir.IfStmt:
		scan(n.Body)
		scan(n.Else)
	case *ir.SwitchStmt:
		for _, c := range n.Cases {
			scan(c.Body)
		}
	case *ir.BlockStmt:
		scan(n.List)
	}
}

// Simplify the recovery test before checking any function. The handler
// body gets the same call-graph and ownership checks as any other body.
func (handlers recoverySites) register(fn *ir.Func, stmt ir.Node, late map[*ir.CallExpr]int) bool {
	d, ok := stmt.(*ir.GoDeferStmt)
	if !ok || d.Op() != ir.ODEFER || d.DeferAt != nil || len(d.Init()) != 0 {
		return false
	}
	call, ok := d.Call.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || call.IsDDD || len(call.Init()) != 0 {
		return false
	}
	lit, ok := call.Fun.(*ir.ClosureExpr)
	if !ok || len(lit.Init()) != 0 || len(lit.Func.Body) == 0 ||
		!recoveryArguments(fn, lit.Func.Type(), call.Args) {
		return false
	}
	cond, report := recoveryCondition(lit.Func)
	if cond == nil && !report {
		return false
	}
	snapshots := len(call.Args)
	ir.WithFunc(fn, func() { snapshots += lowerTerminalStore(fn, d, lit.Func, cond) })
	if !bindRecoveryCaptures(fn, call, lit) {
		return false
	}
	handlers.source[d], handlers.source[lit] = true, true
	handlers.entries[lit.Func] = true
	if report {
		addRecoveryStatus(lit, call, cond)
	} else {
		// Only a pending panic can run this handler.
		*cond = ir.NewBasicLit((*cond).Pos(), types.Types[types.TBOOL], constant.MakeBool(true))
	}
	late[call] = len(call.Args) - snapshots
	return true
}

// The handler is not registered until evaluation of every explicit
// argument succeeds. Reading a named pointer, slice header or
// map handle does not access the underlying storage. The deferred
// call check proves the borrow, checks overlapping arguments and
// retains the saved generation.
// Never admit a call, address computation or other fallible expression
// here: a failure must not reach its own handler.
func recoveryArguments(host *ir.Func, sig *types.Type, args ir.Nodes) bool {
	if sig.IsVariadic() || sig.NumResults() != 0 || sig.NumParams() != len(args) {
		return false
	}
	for i, arg := range args {
		if len(arg.Init()) != 0 || !types.Identical(arg.Type(), sig.Param(i).Type) {
			return false
		}
		if plainResult(arg.Type()) && arg.Op() == ir.OLITERAL {
			continue
		}
		x, ok := arg.(*ir.Name)
		if !ok || x.Op() != ir.ONAME || x.Curfn != host || x.IsClosureVar() {
			return false
		}
		if pointer(x.Type()) || view(x.Type()) || ScalarMapType(x.Type()) {
			if x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.AutoTemp() || x.Addrtaken() {
				return false
			}
		} else if !plainResult(x.Type()) || x.Class != ir.PAUTO && x.Class != ir.PPARAM && x.Class != ir.PPARAMOUT {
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
	if fn.ClosureParent != host || host.Type().HasShape() && !localShape(host) {
		reject(lit, "recovery captures require a unique enclosing frame")
		return false
	}
	if ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE }) {
		reject(lit, "capturing recovery handler cannot contain a nested function literal")
		return false
	}
	// The reader captures the enclosing dictionary even for an
	// integer increment. Never pass it as an ordinary owner or loan.
	// Drop that implicit capture only if the entire handler ignores it.
	if host.Type().HasShape() {
		dict := host.Type().Param(0).Nname
		for i, v := range fn.ClosureVars {
			if v.Outer != dict {
				continue
			}
			var used func(ir.Node) bool
			used = func(n ir.Node) bool {
				return n == v || n == v.Outer || ir.DoChildrenWithHidden(n, used)
			}
			if used(fn) {
				reject(lit, "recovery handler cannot use a captured type dictionary")
				return false
			}
			fn.ClosureVars = slices.Delete(fn.ClosureVars, i, i+1)
			break
		}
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
	liftEnvironment(fn, func(v *ir.Name) bool { return !v.Type().IsPtr() })
}

// liftEnvironment rewrites each captured variable to a parameter. Slots
// whose contents can change between calls are passed by address.
func liftEnvironment(fn *ir.Func, indirect func(*ir.Name) bool) {
	params := make([]*types.Field, len(fn.ClosureVars))
	decls := make([]*ir.Name, len(params))
	bindings := make(map[*ir.Name]*ir.Name, len(params))
	for i, v := range fn.ClosureVars {
		t := v.Type()
		if indirect(v) {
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
				if p.Type() == v.Type() {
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
	// Only the compiler can name an uncommitted right-hand side.
	// Roll back the staged suffix before running user defers. Exclude
	// it from both normal cleanup and any forwarded panic in replay.
	var body ir.Nodes
	if c.ownerSlots != nil && c.ownerSlots.pending != nil {
		heap := c.heap
		first := len(heap)
		for first > 0 && c.ownerSlots.pending.Has(heap[first-1]) {
			first--
		}
		if first < len(heap) {
			if first == 0 && len(c.deferredDrops) != 0 {
				reject(at, "cannot separate pending owners from deferred arguments")
				return nil
			}
			body = c.cleanup(pos, first, nil)
			c.heap = heap[:first]
			defer func() { c.heap = heap }()
		}
	}
	calls, forwarded := c.replay(true)
	body = append(body, calls...)
	body = append(body, c.cleanup(pos, 0, nil)...)
	var results ir.Nodes
	if owner {
		results = ir.Nodes{ir.NewNilExpr(pos, c.fn.Type().Result(0).Type)}
	} else {
		results = c.currentResults(pos, c.canRecover || forwarded)
		if c.signals[c.fn] != nil {
			results = append(results, ir.NewBool(pos, !c.canRecover && !forwarded))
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
