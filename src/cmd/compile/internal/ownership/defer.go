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
	// An AfterFunc worker can still be waiting at frame exit. Its
	// immutable signal is already the saved receiver. Replay the claim
	// in defer order on both normal and exceptional exits.
	if call, ok := n.Call.(*ir.CallExpr); ok && n.DeferAt == nil && len(n.Init()) == 0 && c.depth == 1 {
		if ch := callbackChannel(c.fn, call, "ownershipTimerClaim"); ch != nil && c.shared[ch] {
			c.defers = append(c.defers, deferredCall{call: call})
			return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), nil))
		}
	}
	// A private timer has no observers after its frame exits. No
	// registration survives a park, so the frame exit itself performs
	// the deferred Stop. Reset still needs argument evaluation.
	if call, ok := n.Call.(*ir.CallExpr); ok && n.DeferAt == nil && len(call.Args) == 1 && c.timers.receiver(call) != nil {
		return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), ir.TakeInit(n)))
	}
	if end, deferred := channelClose(n); deferred {
		ch, ok := end.X.(*ir.Name)
		if !ok || !c.shared[ch] || !c.protocol.closes[end] || c.depth != 1 ||
			ch.Class != ir.PPARAM && ch.Class != ir.PAUTO || ch.Addrtaken() || ir.Reassigned(ch) {
			reject(n, "deferred close requires an immutable channel and an exclusive closer")
			return n
		}
		c.defers = append(c.defers, deferredCall{call: closeShared(end)})
		return ir.NewBlockStmt(n.Pos(), nil)
	}
	if c.handlers.source[n] {
		call := n.Call.(*ir.CallExpr)
		// Captures are now arguments. Use the direct entry so each
		// unwind path can copy the call without cloning the literal.
		call.Fun = call.Fun.(*ir.ClosureExpr).Func.Nname
		if c.depth == 1 {
			c.canRecover = true
		} else if len(c.loops) != 0 || c.signals.owner(c.fn) {
			reject(n, "conditional recovery requires a single registration and copyable results")
			return n
		}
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
		deferred := group == nil
		if group != nil {
			for _, a := range call.Args {
				// A loop snapshots scalar inputs, but saved pointers
				// still need the lifetime and bounds checks for defer.
				if a.Type().IsPtr() && !staticDeferArg(call, a) {
					deferred = true
				}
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
		if frameErrorResults(fn.Func) {
			// The two trailing strings refer to static data. A captured
			// argument still needs the normal deferred-borrow checks.
			call.GoDefer = false
			c.checkedCall(call, deferred)
		} else {
			c.call(call, deferred)
		}
		if call.Type() != nil && call.Type().IsPtr() && relaySource(call) == nil {
			reject(call, "discarded owner in deferred call")
			return n
		}
		c.deferredLengths(call)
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
			if staticDeferArg(call, arg) {
				continue
			}
			// A stable frame header is its own snapshot. Keep the
			// allocation live for replay without detaching its record.
			// After replay the frame may still return that array.
			if root := c.sliceArgs[i]; root != nil && arg == root && c.frame[root] != nil && !ir.Reassigned(root) {
				if c.pinned == nil {
					c.pinned = make(map[*ir.Name]bool)
				}
				c.pinned[root] = true
				delete(c.sliceArgs, i)
				continue
			}
			// Map descriptors and stable pointer bindings have the same
			// value at registration and replay. Preserve their names so
			// each exit can verify which keys the table may retain.
			if arg.Type().IsMap() || len(typecheck.Target.OwnershipMapArgs[call]) != 0 && (borrowedKey(c.fn, arg) || c.fixedLocalKey(arg)) {
				continue
			}
			tmp := typecheck.TempAt(arg.Pos(), c.fn, arg.Type())
			if group == nil && c.depth != 1 {
				// SSA liveness does not correlate the guard with the stores
				// on the registering path. Give every incoming edge a value.
				c.deferInit = append(c.deferInit, typecheck.Stmt(ir.NewAssignStmt(arg.Pos(), tmp, nil)))
			}
			if root := c.sliceArgs[i]; root != nil {
				c.deferMarks.Append(c.retainSlice(tmp, root, c.growing[root], nil)...)
				delete(c.sliceArgs, i)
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
	if len(c.sliceArgs) != 0 {
		reject(n, "missing saved slice argument")
	}
	init = append(init, c.deferMarks...)
	c.deferMarks = nil
	d := deferredCall{call: call, recovers: c.handlers.source[n]}
	if c.depth != 1 {
		d.active = typecheck.TempAt(n.Pos(), c.fn, types.Types[types.TBOOL])
		c.deferInit = append(c.deferInit, typecheck.Stmt(ir.NewAssignStmt(n.Pos(), d.active, ir.NewBool(n.Pos(), false))))
		init = append(init, typecheck.Stmt(ir.NewAssignStmt(n.Pos(), d.active, ir.NewBool(n.Pos(), true))))
	}
	c.defers = append(c.defers, d)
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), init))
}

// A negative index denotes a lifted capture, read when the defer runs.
// Explicit arguments are saved at registration.
func (c *checker) pinDeferred(i int, arg ir.Node, l loan) {
	if i < 0 && arg.Op() == ir.ONAME {
		// A fixed local borrow has the same stack address on every
		// exit. The deferred call reads the contents at that address.
		v := arg.(*ir.Name)
		if pointer(v.Type()) && c.localBorrows[v].Root == l.root {
			return
		}
		if l.root != v || c.live[v] != 1 {
			reject(arg, "deferred capture requires a function-local owner")
			return
		}
		if c.observed == nil {
			c.observed = make(map[*ir.Name]bool)
		}
		c.observed[v] = true
		return
	}
	if t := l.root.Type(); !pointer(t) && !view(t) && !pointerSlice(t) {
		// The saved address keeps the stack slot live. Check only
		// indices evaluated here. Earlier bindings have already
		// selected their addresses, even if the index has changed.
		if addr, ok := stackPointerOperand(arg).(*ir.AddrExpr); ok {
			ir.Visit(addr.X, func(n ir.Node) {
				if idx, ok := n.(*ir.IndexExpr); ok && idx.X.Type().IsArray() && !idx.Bounded() {
					reject(idx, "deferred stack borrow requires a proven array index")
				}
			})
		}
		return
	}
	if c.frame != nil && view(l.root.Type()) && (arg != l.root || c.growing[l.root] == nil || c.promoted[l.root] == packetFieldSlice) {
		reject(arg, "a deferred frame slice must be a named allocation")
		return
	}
	switch c.live[l.root] {
	case -1:
		return // the caller keeps the borrowed storage live through return
	case 1:
		if record := c.growing[l.root]; record != nil && view(l.root.Type()) && c.promoted[l.root] != packetFieldSlice {
			if i < 0 {
				reject(arg, "deferred slice needs an explicit argument")
				return
			}
			if c.sliceArgs == nil {
				c.sliceArgs = make(map[int]*ir.Name)
			}
			c.sliceArgs[i] = l.root
			return
		}
		if c.pinned == nil {
			c.pinned = make(map[*ir.Name]bool)
		}
		c.pinned[l.root] = true
		if _, ok := c.deferredSlots[l.root]; ok {
			c.deferOwner(arg, l.root)
		}
	default:
		reject(arg, "deferred borrow must outlive the function body")
	}
}

// A loop registers its slot before checking any of its bindings.
// A one-time capture needs a private slot only at the capture site.
func (c *checker) newSliceSave(p, record *ir.Name) *ir.Name {
	pos := p.Pos()
	saved := typecheck.TempAt(pos, c.fn, record.Type())
	saved.SetNonMergeable(true)
	c.deferInit.Append(typecheck.Stmt(ir.NewAssignStmt(pos, saved, nil)))
	// A saved record is its own cleanup slot. It cannot grow again.
	c.growing[saved] = saved
	c.deferredDrops = append(c.deferredDrops, saved)
	if c.retainedSlices == nil {
		c.retainedSlices = make(map[*ir.Name]bool)
	}
	c.retainedSlices[p] = true
	return saved
}

// retainSlice transfers just the release obligation. The saved argument
// still sees writes to the original array until append exceeds capacity.
// With an empty record, growth must copy even if the allocator could
// extend the array in place. Readers of the same generation leave
// the first release obligation in place. Only loop bindings share a slot.
func (c *checker) retainSlice(arg, p, record, slot *ir.Name) ir.Nodes {
	pos := arg.Pos()
	saved := slot
	if saved == nil {
		saved = c.newSliceSave(p, record)
	}
	pkg := typecheck.Target
	if pkg.OwnershipSliceSaves == nil {
		pkg.OwnershipSliceSaves = make(map[*ir.Func]map[*ir.Name]ir.OwnershipSliceSave)
	}
	if pkg.OwnershipSliceSaves[c.fn] == nil {
		pkg.OwnershipSliceSaves[c.fn] = make(map[*ir.Name]ir.OwnershipSliceSave)
	}
	pkg.OwnershipSliceSaves[c.fn][arg] = ir.OwnershipSliceSave{Owner: p, Record: record, Slot: saved}
	transfer := ir.Nodes{typecheck.Stmt(ir.NewAssignStmt(pos, saved, record)), typecheck.Stmt(ir.NewAssignStmt(pos, record, nil))}
	if slot == nil {
		return transfer
	}
	// The old and new headers may still share a backing array. Only
	// a nonempty current record proves growth acquired new storage.
	// Otherwise leave the original release obligation in place.
	base := typecheck.DotField(pos, record, 0)
	grown := ir.NewBinaryExpr(pos, ir.ONE, base, ir.NewNilExpr(pos, base.Type()))
	body := append(ir.Nodes{dropSlice(pos, saved)}, transfer...)
	return ir.Nodes{typecheck.Stmt(ir.NewIfStmt(pos, grown, body, nil))}
}

func (c *checker) deferredCalls() ir.Nodes {
	calls, _ := c.replay(nil)
	return calls
}

// replay reports whether it emitted a separate failure return. On that
// path the caller must observe the panic without seeing partial results.
// The continuation then represents only successful recovery.
func (c *checker) replay(origin *panicOrigin) (ir.Nodes, bool) {
	unwinding := origin != nil
	observations := c.handlers.observations
	track := observations != nil && observations.assertions != nil
	var sources []panicOrigin
	if track && unwinding {
		sources = append(sources, *origin)
	}
	initialPanic := unwinding
	var calls, group ir.Nodes
	var pending *ir.Name
	for i := len(c.defers) - 1; i >= 0; i-- {
		d := c.defers[i]
		report := d.recovers && recoveryStatus(directTarget(d.call))
		if d.recovers && !report && pending == nil && !unwinding {
			continue
		}
		call := ir.DeepCopy(src.NoXPos, d.call)
		pos := call.Pos()
		target := directTarget(call)
		fallible := c.signals[target] != nil
		if track {
			if d.recovers {
				if observations.assertions[target] != nil {
					observations.inputs[call.(*ir.CallExpr)] = sources
				}
				// A conditional registration can leave the original
				// panic pending for the next handler.
				if d.active == nil {
					sources = nil
				}
			} else if fallible {
				sources = append(sources, panicOrigin{callee: target})
			}
		}
		// A conditional handler may leave a panic pending. Share the
		// same bit with fallible calls until an unconditional handler
		// consumes it on every path.
		if pending == nil && (fallible || d.recovers && d.active != nil && unwinding) {
			pending = typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
			group.Append(typecheck.Stmt(ir.NewAssignStmt(pos, pending, ir.NewBool(pos, unwinding))))
		}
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
		switch {
		case d.recovers && pending != nil:
			// A successful recover ends this panic, including any
			// earlier panic superseded in the same frame.
			if !report {
				call = typecheck.Stmt(ir.NewIfStmt(pos, pending, ir.Nodes{call}, nil))
			}
			if d.active != nil {
				clear := typecheck.Stmt(ir.NewAssignStmt(pos, pending, ir.NewBool(pos, false)))
				group.Append(typecheck.Stmt(ir.NewIfStmt(pos, d.active, ir.Nodes{call, clear}, nil)))
				continue
			}
			group.Append(call)
			block := ir.NewBlockStmt(pos, group)
			c.handlers.groups[block] = nil
			calls.Append(typecheck.Stmt(block))
			pending, group = nil, nil
			continue
		case fallible:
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
		// No unconditional handler was registered. A private failure
		// result has a checked caller on every edge. An inactive
		// registration must forward the original panic to that caller.
		if !initialPanic || c.canRecover || c.signals[c.fn] == nil || c.signals.owner(c.fn) || c.completion != nil {
			reject(pending, "missing recovery guard for deferred failure")
			return calls, false
		}
		pos := pending.Pos()
		fail := append(c.currentResults(pos, false), ir.NewBool(pos, true))
		body := append(c.cleanup(pos, frameExit(nil)), ir.NewReturnStmt(pos, fail))
		group.Append(ir.NewIfStmt(pos, pending, body, nil))
		block := ir.NewBlockStmt(pos, group)
		c.handlers.groups[block] = c.fn
		calls.Append(typecheck.Stmt(block))
		return calls, true
	}
	// A WaitGroup completion is registered before user code. Signal
	// only after all registered calls have run. A task cancelled by
	// process exit takes the existing cleanup path without signaling.
	if ch := c.completion; ch != nil {
		pos := c.fn.Endlineno
		if c.joinChildren {
			handle := typecheck.ConvNop(ch, types.Types[types.TUNSAFEPTR])
			calls = append(calls, c.workerGuard(pos, "ownershipJoinChildren", handle))
		} else {
			send := ir.NewSendStmt(pos, ch, ir.NewZero(pos, ch.Type().Elem()))
			calls = append(calls, c.exchange(send, ch, send.Value, nil))
		}
	}
	return calls, false
}

// Always call the helper, even during an existing panic. Only a
// successful call needs to read the previous state.
func deferUpdate(call *ir.CallExpr, pending *ir.Name) ir.Node {
	call.GoDefer = false
	call.SetType(types.Types[types.TBOOL])
	update := ir.NewLogicalExpr(call.Pos(), ir.OOROR, call, pending)
	return typecheck.Stmt(ir.NewAssignStmt(call.Pos(), pending, update))
}

// Print literals and the address of a static dictionary are the same at
// registration and replay. The checker still validates the hidden argument.
// Frame layout, argument saving and replay must skip the same operands.
func staticDeferArg(call *ir.CallExpr, arg ir.Node) bool {
	switch call.Op() {
	case ir.OPRINT, ir.OPRINTLN:
		return arg.Op() == ir.OLITERAL
	case ir.OCALLFUNC:
		return call.Args[0] == arg && staticDictionaryAddress(arg)
	}
	return false
}
