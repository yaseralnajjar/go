// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Calls are evaluated in source order using separate parameter slots.
// The graph outlives each call. A returned link still names its original
// object, including when it points inside another object.
func (f *graphFrame) call(call *ir.CallExpr) graphValue {
	target := collectionTarget(call)
	if target == nil || !GraphTemplate(f.bodies.pkg, target) || len(call.Init()) != 0 || len(call.Fun.Init()) != 0 || call.RType != nil || call.GoDefer || call.IsDDD || call.DeferAt != nil || len(call.KeepAlive) != 0 || f.active[target] {
		return f.fail(call)
	}
	body := f.bodies.body(target)
	if body == nil || len(body.Type().RecvParams()) != len(call.Args) {
		return f.fail(call)
	}
	frame := graphFrame{parent: f, closedGraph: f.closedGraph, fn: body, vars: make(map[*ir.Name]graphValue)}
	// Argument reads can conflict with calls in later arguments.
	// All arguments are bound before the body starts, so those
	// reads no longer compete with writes made by the body.
	args := *f
	args.parent = f
	args.reads = nil
	for i, p := range body.Type().RecvParams() {
		v := args.expr(call.Args[i])
		x, ok := p.Nname.(*ir.Name)
		if !ok || x == nil || v.typ == nil || !types.IdenticalStrict(v.typ, p.Type) || x.Curfn != body || x.Class != ir.PPARAM {
			return f.fail(call)
		}
		frame.vars[x] = v
	}
	f.active[target] = true
	result, returned := frame.block(body.Body)
	delete(f.active, target)
	if body.Type().NumResults() == 1 && (!returned || result.typ == nil || !types.IdenticalStrict(result.typ, body.Type().Result(0).Type)) {
		return f.fail(call)
	}
	return result
}

func (f *graphFrame) block(list ir.Nodes) (graphValue, bool) {
	for _, stmt := range list {
		if f.bad != nil || f.budget <= 0 {
			return f.fail(stmt), false
		}
		f.budget--
		clear(f.reads)
		switch n := stmt.(type) {
		case *ir.AssignStmt:
			if len(n.Init()) != 0 {
				x, ok := n.X.(*ir.Name)
				if !ok || !recordDecl(n, x) {
					return f.fail(n), false
				}
			}
			f.assign(n.X, n.Y, ir.OAS)
		case *ir.AssignOpStmt:
			if len(n.Init()) != 0 {
				return f.fail(n), false
			}
			f.assign(n.X, n.Y, n.AsOp)
		case *ir.CallExpr:
			f.call(n)
		case *ir.IfStmt:
			if _, ret := f.block(n.Init()); ret {
				return f.fail(n), false
			}
			b, ok := graphTruth(f.expr(n.Cond))
			if !ok {
				return f.conflict(n.Cond, "graph operation requires a statically known branch"), false
			}
			arm := n.Else
			if b {
				arm = n.Body
			}
			if v, ret := f.block(arm); ret {
				return v, true
			}
		case *ir.ReturnStmt:
			if len(n.Init()) != 0 {
				return f.fail(n), false
			}
			if len(n.Results) == 0 {
				return graphValue{}, true
			}
			if len(n.Results) != 1 {
				return f.fail(n), false
			}
			return f.expr(n.Results[0]), true
		default:
			return f.fail(n), false
		}
	}
	return graphValue{}, false
}

func (f *graphFrame) touches(n ir.Node) bool {
	return anyWithHidden(n, func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.CallExpr:
			target := collectionTarget(n)
			return target != nil && GraphTemplate(f.bodies.pkg, target)
		case *ir.Name:
			_, ok := f.vars[n]
			return ok
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				if _, ok := f.vars[v.Canonical()]; ok {
					return true
				}
			}
		}
		return false
	})
}

// Only scalar results may leave the graph. Do not splice code into a
// short-circuit operand, a repeated body or a concurrent operation.
func (f *graphFrame) output(n ir.Node) ir.Node {
	if !f.touches(n) {
		return n
	}
	v := f.expr(n)
	if v.leaf == nil || !(scalar(n.Type()) || n.Type().IsString() && v.leaf.Op() == ir.OLITERAL) || !types.IdenticalStrict(v.leaf.Type(), n.Type()) {
		f.fail(n)
		return n
	}
	return v.leaf
}

func graphRecord(t *types.Type) bool {
	if t != nil && t.IsPtr() {
		t = t.Elem()
	}
	return graphFamily(t)
}

func (f *graphFrame) statement(stmt ir.Node) ir.Node {
	if as, ok := stmt.(*ir.AssignStmt); ok {
		if x, ok := as.X.(*ir.Name); ok && x.Curfn == f.fn && x.Class == ir.PAUTO && graphRecord(x.Type()) && recordDecl(as, x) {
			if as.Y == nil {
				f.vars[x] = graphZero(x, x.Type())
				return nil
			}
			if as.Def && x.Defn == as {
				v := f.expr(as.Y)
				if v.typ == nil || !types.IdenticalStrict(x.Type(), v.typ) {
					f.fail(as)
				}
				if f.bad == nil {
					f.vars[x] = v.copied(nil)
				}
				return nil
			}
		}
	}
	if !f.touches(stmt) {
		return stmt
	}
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if len(n.Init()) != 0 {
			x, ok := n.X.(*ir.Name)
			if !ok || !recordDecl(n, x) {
				break
			}
		}
		if f.touches(n.X) {
			f.assign(n.X, n.Y, ir.OAS)
			return nil
		}
		if x, ok := n.X.(*ir.Name); ok && x.Curfn == f.fn && x.Class == ir.PAUTO && !x.Addrtaken() {
			n.Y = f.output(n.Y)
			return n
		}
	case *ir.BlockStmt:
		if len(n.Init()) != 0 {
			break
		}
		n.List = f.statements(n.List)
		return n
	case *ir.IfStmt:
		// Materialize the condition once. A dynamic condition may
		// select ordinary code, but cannot split the graph state.
		// The final reference audit checks both remaining arms.
		if len(n.Init()) != 0 || !f.touches(n.Cond) {
			break
		}
		n.Cond = f.output(n.Cond)
		if f.bad == nil && ir.IsConst(n.Cond, constant.Bool) {
			branch := n.Else
			if ir.BoolVal(n.Cond) {
				branch = n.Body
			}
			return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), f.statements(branch)))
		}
		return n
	case *ir.ForStmt:
		f.walk(n)
		return nil
	case *ir.AssignOpStmt:
		if x, ok := n.X.(*ir.Name); ok && x.Curfn == f.fn && x.Class == ir.PAUTO && scalar(x.Type()) && !x.Addrtaken() && len(n.Init()) == 0 {
			n.Y = f.output(n.Y)
			return n
		}
		if len(n.Init()) == 0 && f.touches(n.X) {
			f.assign(n.X, n.Y, n.AsOp)
			return nil
		}
	case *ir.ReturnStmt:
		if len(n.Init()) == 0 && len(n.Results) == 1 {
			n.Results[0] = f.output(n.Results[0])
			return n
		}
	case *ir.CallExpr:
		if n.Op() == ir.OCALLFUNC {
			f.call(n)
			return nil
		}
		if (n.Op() == ir.OPRINT || n.Op() == ir.OPRINTLN) && len(n.Init()) == 0 {
			for i, a := range n.Args {
				if !f.touches(a) && a.Op() != ir.OLITERAL && a.Op() != ir.ONAME {
					f.fail(a)
					return n
				}
				n.Args[i] = f.output(a)
			}
			return n
		}
	}
	f.fail(stmt)
	return stmt
}

// Isolate each statement list's prefix. In particular, evaluating a
// condition can generate scalar stores that must precede the first
// statement of the selected branch.
func (f *graphFrame) statements(list ir.Nodes) ir.Nodes {
	outer := f.prefix
	f.prefix = nil
	var body ir.Nodes
	for _, stmt := range list {
		clear(f.reads)
		op := f.statement(stmt)
		if f.bad != nil {
			break
		}
		body = append(body, f.prefix...)
		f.prefix = nil
		if op != nil {
			body = append(body, op)
		}
	}
	f.prefix = outer
	return body
}

func (b *graphBodies) project(fn *ir.Func) {
	g := closedGraph{bodies: b, caller: fn, active: make(map[*ir.Func]bool)}
	f := graphFrame{closedGraph: &g, fn: fn, vars: make(map[*ir.Name]graphValue)}
	if !f.touches(fn) {
		return
	}
	if ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		reject(fn, "cannot jump across a graph binding")
		return
	}
	// Bound the work through diamonds in the acyclic call graph.
	g.budget = 8 * recordCost(fn)
	body := f.statements(fn.Body)
	if g.bad != nil {
		reject(g.bad, g.reason)
		return
	}
	// A hidden operand or capture still pointing at a virtual object
	// would outlive the binding. Audit all resulting statements before
	// retiring any local declarations.
	for _, op := range body {
		if f.touches(op) {
			reject(op, "graph reference escapes its checked operation")
			return
		}
	}
	fn.Body = body
	var dead discardedLocals
	for x := range f.vars {
		dead.Add(x)
	}
	dead.remove(fn)
}
