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

// Each entry is one static call or the drain for one bounded loop. Entries
// execute in reverse source order; the loop drain orders its own registrations.
type deferredCall struct {
	call     ir.Node
	recovers bool
	active   *ir.Name // nil for an unconditional site
}

func (c *checker) deferCall(n *ir.GoDeferStmt) ir.Node {
	if c.handlers[n] {
		call := n.Call.(*ir.CallExpr)
		// Captures are now arguments. Use the direct entry so each
		// unwind path can copy the call without cloning the literal.
		call.Fun = call.Fun.(*ir.ClosureExpr).Func.Nname
		c.canRecover = true
	}
	var group *rangeDefers
	if len(c.loops) != 0 {
		group = c.loops[len(c.loops)-1].defers
		if group == nil {
			reject(n, "defer requires a direct call outside a loop or a non-nested range with a constant bound of at most 64")
			return n
		}
	}
	call, ok := n.Call.(*ir.CallExpr)
	if !ok || n.DeferAt != nil {
		reject(n, "defer requires a direct call outside a loop")
		return n
	}
	if len(call.Init()) != 0 {
		reject(call, "unsupported deferred call initializer")
		return n
	}
	init := ir.TakeInit(n)
	var args ir.Nodes
	switch call.Op() {
	case ir.OPRINT, ir.OPRINTLN:
		c.printValues(call)
		call.GoDefer = false
		args = call.Args
	case ir.OCALLFUNC:
		fn, ok := call.Fun.(*ir.Name)
		if !ok || fn.Class != ir.PFUNC {
			reject(n, "defer requires a named function")
			return n
		}
		if c.signals[fn.Func] != nil {
			if !c.canRecover || c.signals.value(fn.Func) || c.signals.owner(fn.Func) {
				reject(call, "panicking helper requires a direct checked call or a resultless defer after a recovery handler")
				return n
			}
		}
		if group != nil {
			for _, a := range call.Args {
				if a.Op() == ir.OBYTES2STR {
					reject(a, "temporary byte string requires an immediate call")
					return n
				}
				if a.Type().IsMap() {
					reject(n, "deferred map borrow in a loop")
					return n
				}
			}
		}
		c.call(call, group == nil)
		if call.Type() != nil && call.Type().IsPtr() && relaySource(call) == nil {
			reject(call, "discarded owner in deferred call")
			return n
		}
		args = call.Args[c.late[call]:]
	default:
		reject(n, "unsupported deferred call")
		return n
	}
	var saved ir.Nodes
	if len(args) != 0 {
		saved = make(ir.Nodes, 0, len(args))
		values := make(ir.Nodes, 0, len(args))
		for i, arg := range args {
			if literalPrintArg(call, arg) {
				continue
			}
			// A map name always denotes the same descriptor. Keep the
			// verified name for walk. A later mutation changes the
			// contents a deferred call sees, just as in ordinary Go.
			if arg.Type().IsMap() {
				continue
			}
			tmp := typecheck.TempAt(arg.Pos(), c.fn, arg.Type())
			if group == nil && c.depth != 1 {
				// SSA liveness does not correlate the guard with the stores
				// on the registering path. Give every incoming edge a value.
				c.deferInit = append(c.deferInit, typecheck.Stmt(ir.NewAssignStmt(arg.Pos(), tmp, nil)))
			}
			values.Append(arg)
			saved.Append(tmp)
			args[i] = tmp
		}
		if len(saved) != 0 {
			// Use the same simultaneous assignment as normalizeGoDeferCall.
			// Splitting the stores changes when ordinary Go reads a variable
			// relative to a later argument that calls a function.
			init = append(init, typecheck.Stmt(ir.NewAssignListStmt(n.Pos(), ir.OAS2, saved, values)))
		}
	}
	if group != nil {
		return group.register(n, call, saved, init)
	}
	d := deferredCall{call: call, recovers: c.handlers[n]}
	if c.depth != 1 {
		d.active = typecheck.TempAt(n.Pos(), c.fn, types.Types[types.TBOOL])
		c.deferInit = append(c.deferInit, typecheck.Stmt(ir.NewAssignStmt(n.Pos(), d.active, ir.NewBool(n.Pos(), false))))
		init = append(init, typecheck.Stmt(ir.NewAssignStmt(n.Pos(), d.active, ir.NewBool(n.Pos(), true))))
	}
	c.defers = append(c.defers, d)
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), init))
}

func (c *checker) pinDeferred(arg ir.Node, l loan) {
	if t := l.root.Type(); !pointer(t) && !view(t) && !pointerSlice(t) {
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

func (c *checker) deferredCalls(unwinding bool) ir.Nodes {
	var calls, group ir.Nodes
	var pending *ir.Name
	for i := len(c.defers) - 1; i >= 0; i-- {
		d := c.defers[i]
		report := d.recovers && recoveryStatus(directTarget(d.call))
		if d.recovers && !report && pending == nil && !unwinding {
			continue
		}
		call := ir.DeepCopy(src.NoXPos, d.call)
		if d.recovers {
			if report {
				args := call.(*ir.CallExpr).Args
				if pending != nil {
					args[0] = pending
				} else {
					args[0] = typecheck.DefaultLit(ir.NewBool(call.Pos(), unwinding), types.Types[types.TBOOL])
				}
			}
			unwinding = false
		}
		if orig, ok := d.call.(*ir.CallExpr); ok {
			proofs := typecheck.Target.OwnershipMapArgs
			if args := proofs[orig]; len(args) != 0 {
				// Each exit has its own direct call. Verify the copied
				// operands against the original registration at walk.
				proofs[call.(*ir.CallExpr)] = args
			}
		}
		pos := call.Pos()
		switch {
		case d.recovers && pending != nil:
			// A successful recover ends this panic, including any
			// earlier panic superseded in the same frame.
			if !report {
				call = typecheck.Stmt(ir.NewIfStmt(pos, pending, ir.Nodes{call}, nil))
			}
			group.Append(call)
			calls.Append(typecheck.Stmt(ir.NewBlockStmt(pos, group)))
			pending, group = nil, nil
			continue
		case c.signals[directTarget(call)] != nil:
			if pending == nil {
				pending = typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
				group.Append(typecheck.Stmt(ir.NewAssignStmt(pos, pending, ir.NewBool(pos, unwinding))))
			}
			call = deferUpdate(call.(*ir.CallExpr), pending)
		}
		if d.active != nil {
			call = typecheck.Stmt(ir.NewIfStmt(call.Pos(), d.active, ir.Nodes{call}, nil))
		}
		if pending != nil {
			group.Append(call)
		} else {
			calls.Append(call)
		}
	}
	if pending != nil {
		reject(pending, "missing recovery guard for deferred failure")
	}
	// A WaitGroup completion is registered before user code. Signal
	// only after all registered calls have run. A task cancelled by
	// process exit takes the existing cleanup path without signaling.
	if ch := c.completion; ch != nil {
		pos := c.fn.Endlineno
		send := ir.NewSendStmt(pos, ch, ir.NewZero(pos, ch.Type().Elem()))
		calls = append(calls, c.exchange(send, ch, send.Value, nil))
	}
	return calls
}

// Always call the helper, even during an existing panic. Only a
// successful call needs to read the previous state.
func deferUpdate(call *ir.CallExpr, pending *ir.Name) ir.Node {
	call.GoDefer = false
	call.SetType(types.Types[types.TBOOL])
	update := ir.NewLogicalExpr(call.Pos(), ir.OOROR, call, pending)
	return typecheck.Stmt(ir.NewAssignStmt(call.Pos(), pending, update))
}

// Constants have no evaluation to save. Registration and replay must
// agree on the position of every dynamic operand, including named types.
func literalPrintArg(call *ir.CallExpr, arg ir.Node) bool {
	return (call.Op() == ir.OPRINT || call.Op() == ir.OPRINTLN) && arg.Op() == ir.OLITERAL
}
