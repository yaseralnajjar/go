// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Each site runs at most once per invocation. An exit can therefore run the
// registered calls in reverse source order without allocating a defer chain.
type deferredCall struct {
	call   ir.Node
	active *ir.Name // nil for an unconditional site
}

func (c *checker) deferCall(n *ir.GoDeferStmt) ir.Node {
	call, ok := n.Call.(*ir.CallExpr)
	if !ok || n.DeferAt != nil || len(c.loops) != 0 {
		reject(n, "defer requires a direct call outside a loop")
		return n
	}
	if len(call.Init()) != 0 {
		reject(call, "unsupported deferred call initializer")
		return n
	}
	init := ir.TakeInit(n)
	var delayed ir.Node
	switch call.Op() {
	case ir.OPRINT, ir.OPRINTLN:
		delayed = c.stmt(call, false)
	case ir.OCALLFUNC:
		fn, ok := call.Fun.(*ir.Name)
		if !ok || fn.Class != ir.PFUNC {
			reject(n, "defer requires a named function")
			return n
		}
		c.call(call, true)
		if call.Type() != nil && call.Type().IsPtr() {
			reject(call, "discarded owner in deferred call")
			return n
		}
		for i, arg := range call.Args {
			tmp := typecheck.TempAt(arg.Pos(), c.fn, arg.Type())
			if c.depth != 1 {
				// SSA liveness does not correlate the guard with the stores
				// on the registering path. Give every incoming edge a value.
				c.deferInit = append(c.deferInit, typecheck.Stmt(ir.NewAssignStmt(arg.Pos(), tmp, nil)))
			}
			init = append(init, typecheck.Stmt(ir.NewAssignStmt(arg.Pos(), tmp, arg)))
			call.Args[i] = tmp
		}
		delayed = call
	default:
		reject(n, "unsupported deferred call")
		return n
	}
	d := deferredCall{call: delayed}
	if c.depth != 1 {
		d.active = typecheck.TempAt(n.Pos(), c.fn, types.Types[types.TBOOL])
		c.deferInit = append(c.deferInit, typecheck.Stmt(ir.NewAssignStmt(n.Pos(), d.active, ir.NewBool(n.Pos(), false))))
		init = append(init, typecheck.Stmt(ir.NewAssignStmt(n.Pos(), d.active, ir.NewBool(n.Pos(), true))))
	}
	c.defers = append(c.defers, d)
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), init))
}

func (c *checker) pinDeferred(arg ir.Node, l loan) {
	if !pointer(l.root.Type()) && !view(l.root.Type()) {
		return // the captured address keeps the local stack slot live
	}
	switch c.live[l.root] {
	case -1:
		return // the caller keeps the borrowed storage live through return
	case 1:
		if c.pinned == nil {
			c.pinned = make(map[*ir.Name]bool)
		}
		c.pinned[l.root] = true
	default:
		reject(arg, "deferred borrow must outlive the function body")
	}
}

func (c *checker) deferredCalls() ir.Nodes {
	var calls ir.Nodes
	for i := len(c.defers) - 1; i >= 0; i-- {
		d := c.defers[i]
		call := ir.DeepCopy(src.NoXPos, d.call)
		if d.active != nil {
			call = typecheck.Stmt(ir.NewIfStmt(call.Pos(), d.active, ir.Nodes{call}, nil))
		}
		calls = append(calls, call)
	}
	return calls
}
