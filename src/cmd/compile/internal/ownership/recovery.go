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
	lifted       map[*ir.Func]*ir.CallExpr // direct defer literals, including recovery
	lengths      map[*ir.Name]int64        // minimum lengths of saved arguments
	source       map[ir.Node]bool
	entries      map[*ir.Func]bool
	groups       map[*ir.BlockStmt]*ir.Func
	observations *panicObservations
}

// Only an unconditional recovery handler protects subsequent statements.
// A conditional handler may recover first. Its registration bit
// determines whether the earlier handler or caller observes the panic.
// Never treat a conditional registration as proof of protection.
func deferredLiterals(funcs []*ir.Func, late map[*ir.CallExpr]int) recoverySites {
	handlers := recoverySites{
		lifted:       make(map[*ir.Func]*ir.CallExpr),
		lengths:      make(map[*ir.Name]int64),
		source:       make(map[ir.Node]bool),
		entries:      make(map[*ir.Func]bool),
		groups:       make(map[*ir.BlockStmt]*ir.Func),
		observations: new(panicObservations),
	}
	for _, fn := range funcs {
		handlers.discover(fn, fn.Body, late)
	}
	return handlers
}

// A conditional site runs at most once. Range and ordinary loops need
// independent registration storage for each iteration.
func (handlers recoverySites) discover(fn *ir.Func, body ir.Nodes, late map[*ir.CallExpr]int) {
	for _, stmt := range body {
		switch n := stmt.(type) {
		case *ir.GoDeferStmt:
			handlers.register(fn, n, late)
		case *ir.IfStmt:
			handlers.discover(fn, n.Body, late)
			handlers.discover(fn, n.Else, late)
		case *ir.SwitchStmt:
			for _, c := range n.Cases {
				handlers.discover(fn, c.Body, late)
			}
		case *ir.BlockStmt:
			handlers.discover(fn, n.List, late)
		}
	}
}

// Simplify the recovery test before checking any function. The handler
// body gets the same call-graph and ownership checks as any other body.
func (handlers recoverySites) register(fn *ir.Func, d *ir.GoDeferStmt, late map[*ir.CallExpr]int) {
	if d.Op() != ir.ODEFER || d.DeferAt != nil || len(d.Init()) != 0 {
		return
	}
	call, ok := d.Call.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || call.IsDDD || len(call.Init()) != 0 {
		return
	}
	lit, ok := call.Fun.(*ir.ClosureExpr)
	if !ok || len(lit.Init()) != 0 || len(lit.Func.Body) == 0 {
		return
	}
	// recoveryCondition can remove the recover expression. Check
	// the arguments before committing that rewrite.
	var cond *ir.Node
	var report bool
	var assertion *recoveryAssertion
	if recoveryArguments(fn, lit.Func.Type(), call.Args) {
		cond, report = recoveryCondition(lit.Func)
		if cond == nil && !report {
			cond = recoveryValue(&lit.Func.Body[0])
			if cond == nil {
				assertion = assertedRecovery(lit.Func)
			}
			report = cond != nil || assertion != nil
		}
	}
	if cond == nil && !report {
		// Ordinary literals share the environment and registration
		// rules, but do not establish a recovery boundary.
		body := lit.Func
		if !concreteBody(fn) || body.ClosureParent != fn || len(body.ClosureVars) == 0 ||
			body.Type().NumResults() != 0 || body.Type().IsVariadic() || body.Type().HasShape() {
			return
		}
		n := len(body.ClosureVars)
		saved, invalid := bindDeferredCaptures(fn, call, lit, false)
		if invalid != nil {
			return
		}
		handlers.lifted[body] = call
		late[call] = n - saved
		call.Fun = body.Nname
		return
	}
	snapshots := len(call.Args)
	ir.WithFunc(fn, func() { snapshots += handlers.observations.lowerTerminalStore(fn, d, lit.Func, cond) })
	if lit.Func.IsClosure() {
		if !checkRecoveryFrame(fn, lit) {
			return
		}
		saved, invalid := bindDeferredCaptures(fn, call, lit, true)
		if invalid != nil {
			reject(invalid, "recovery handler may capture only scalar slots, small pointer-free aggregates, read-only local owners or stable slice and map bindings")
			return
		}
		snapshots += saved
	}
	handlers.source[d], handlers.source[lit] = true, true
	handlers.entries[lit.Func] = true
	handlers.lifted[lit.Func] = call
	if report {
		if assertion != nil {
			assertion.lower(lit, call)
			handlers.observations.add(lit.Func, assertion)
		} else {
			addRecoveryStatus(lit, call, cond)
		}
	} else {
		// Only a pending panic can run this handler.
		*cond = ir.NewBasicLit((*cond).Pos(), types.Types[types.TBOOL], constant.MakeBool(true))
	}
	late[call] = len(call.Args) - snapshots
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
		if pointer(x.Type()) || view(x.Type()) || BorrowableMapType(x.Type()) {
			if x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.AutoTemp() || x.Addrtaken() {
				return false
			}
		} else if !plainResult(x.Type()) || x.Class != ir.PAUTO && x.Class != ir.PPARAM && x.Class != ir.PPARAMOUT {
			return false
		}
	}
	return true
}

// checkRecoveryFrame validates the enclosing frame and drops an unused
// implicit dictionary before binding the handler's ordinary captures.
func checkRecoveryFrame(host *ir.Func, lit *ir.ClosureExpr) bool {
	fn := lit.Func
	if fn.ClosureParent != host || host.Type().HasShape() && !recoveryShape(host) {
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
	return true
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
	if p := c.handlers.observations; p != nil && p.bounds[n] {
		c.dead = true
		return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), c.unwind(n, panicOrigin{fault: faultRuntime})))
	}
	if src, ok := staticPanic(n); ok {
		c.dead = true
		body := ir.TakeInit(n)
		body = append(body, c.unwind(n, src)...)
		return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body))
	}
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
	body = append(body, c.unwind(n, panicOrigin{payload: conv.X.Type()})...)
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body))
}

// unwind exits one frame. Defers can still access the frame's owners and
// modify named results. Only read those results after the last defer.
func (c *checker) unwind(at ir.Node, origin panicOrigin) ir.Nodes {
	owner := c.signals.owner(c.fn) && !c.canRecover
	if !c.handlesFault() {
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
			body = c.cleanup(pos, scopeExit(first))
			c.heap = heap[:first]
			defer func() { c.heap = heap }()
		}
	}
	if p := c.handlers.observations; p != nil && p.escaping != nil && !c.canRecover {
		p.escaping[c.fn] = append(p.escaping[c.fn], origin)
	}
	calls, forwarded := c.replay(&origin)
	body = append(body, calls...)
	body = append(body, c.cleanup(pos, frameExit(nil))...)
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

// recoveryValue follows only the first evaluation of a deferred body.
// Its result can be used as data, including in arguments and assignments.
// Never cross a call, a potentially failing operand or a short circuit.
// A later recover cannot retroactively protect an earlier operation.
func recoveryValue(slot *ir.Node) *ir.Node {
	for *slot != nil {
		node := *slot
		if as, ok := node.(*ir.AssignStmt); ok {
			if as.X.Op() != ir.ONAME || len(as.X.Init()) != 0 {
				return nil
			}
			for _, n := range as.Init() {
				decl, ok := n.(*ir.Decl)
				if !ok || decl.X != as.X || len(decl.Init()) != 0 {
					return nil
				}
			}
			slot = &as.Y
			continue
		}
		if len(node.Init()) != 0 {
			return nil
		}
		switch n := node.(type) {
		case *ir.BinaryExpr:
			if n.Op() == ir.OEQ || n.Op() == ir.ONE {
				x, y := n.X, n.Y
				if ir.IsNil(x) {
					x, y = y, x
				}
				if x.Op() == ir.ORECOVER && ir.IsNil(y) && len(x.Init()) == 0 && len(y.Init()) == 0 {
					return slot
				}
			}
			slot = &n.X
		case *ir.IfStmt:
			slot = &n.Cond
		case *ir.LogicalExpr:
			slot = &n.X
		case *ir.UnaryExpr:
			if n.Op() != ir.ONOT {
				return nil
			}
			slot = &n.X
		case *ir.ConvExpr:
			if n.Op() != ir.OCONV && n.Op() != ir.OCONVNOP {
				return nil
			}
			slot = &n.X
		case *ir.CallExpr:
			if n.GoDefer || n.Op() != ir.OPRINT && n.Op() != ir.OPRINTLN && directTarget(n) == nil {
				return nil
			}
			i := 0
			for i < len(n.Args) && n.Args[i].Op() == ir.OLITERAL && len(n.Args[i].Init()) == 0 {
				i++
			}
			if i == len(n.Args) {
				return nil
			}
			slot = &n.Args[i]
		default:
			return nil
		}
	}
	return nil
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
func recoveryParam(lit *ir.ClosureExpr, call *ir.CallExpr, sym string, zero ir.Node) *ir.Name {
	fn := lit.Func
	pos := lit.Pos()
	typ := zero.Type()
	name := ir.NewNameAt(pos, typecheck.Lookup(sym), typ)
	name.Class, name.Curfn = ir.PPARAM, fn
	param := types.NewField(pos, name.Sym(), typ)
	param.Nname = name
	fn.Dcl = append([]*ir.Name{name}, fn.Dcl...)
	params := append([]*types.Field{param}, fn.Type().Params()...)
	fn.Nname.SetType(types.NewSignature(nil, params, nil))
	lit.SetType(fn.Type())
	call.Args = append(ir.Nodes{zero}, call.Args...)
	return name
}

func recoveryBit(lit *ir.ClosureExpr, call *ir.CallExpr, sym string) *ir.Name {
	return recoveryParam(lit, call, sym, ir.NewBasicLit(lit.Pos(), types.Types[types.TBOOL], constant.MakeBool(false)))
}

func addRecoveryStatus(lit *ir.ClosureExpr, call *ir.CallExpr, cond *ir.Node) {
	name := recoveryBit(lit, call, ".panicking")
	if cond == nil {
		return
	}
	if (*cond).Op() == ir.OEQ {
		not := ir.NewUnaryExpr((*cond).Pos(), ir.ONOT, name)
		not.SetType(name.Type())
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
