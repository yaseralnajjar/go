// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"internal/abi/ownershipabi"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func selectTimer(cc *ir.CommClause) *ir.CallExpr {
	as, ok := cc.Comm.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OSELRECV2 || len(as.Rhs) != 1 || as.Def {
		return nil
	}
	recv, ok := as.Rhs[0].(*ir.UnaryExpr)
	if !ok || !discardedReceive(recv, as) {
		return nil
	}
	return afterReceive(recv)
}

func (c *checker) startDeadline(dst *ir.Name, duration ir.Node) ir.Node {
	c.value(duration)
	return timerStore(dst.Pos(), dst, timerDeadline(duration))
}

// A default case lets us choose without parking or registering a waiter.
// Evaluate all send values in source order before probing any queue. A
// channel expression must be a stable handle, with no evaluation effects.
// The first probe returns a parallel worker to the primary M. From there
// until the exchange the queues cannot change.
func (c *checker) selectStmt(sel *ir.SelectStmt) ir.Node {
	if len(sel.Cases) == 0 {
		reject(sel, "unsupported statement SELECT: expected up to 64 shared communications")
		return sel
	}
	var fallback *ir.CommClause
	var timers int
	var borrowed bool
	for _, cc := range sel.Cases {
		if len(cc.Init()) != 0 {
			reject(cc, "unsupported select initializer")
			return sel
		}
		if cc.Comm == nil {
			fallback = cc
		} else if timer := c.timers.selected(cc); selectTimer(cc) != nil || timer.slot != nil {
			borrowed = borrowed || timer.gate != nil
			timers++
		}
	}
	count := len(sel.Cases)
	if fallback != nil {
		count--
	}
	if timers > 1 && timers == count && !borrowed {
		reject(sel, "multiple deadlines require a shared channel case")
		return sel
	}
	if (count > timers || borrowed) && c.shared == nil {
		reject(sel, "unsupported statement SELECT: expected shared communications")
		return sel
	}
	if count > ownershipabi.MaxSelectCases {
		reject(sel, "select supports up to 64 shared communications")
		return sel
	}
	pos := sel.Pos()
	body := ir.TakeInit(sel)
	var probes, deadlines, register ir.Nodes
	var now *ir.Name
	var cases []*ir.CaseClause
	var ready *ir.Name
	if count > 1 || borrowed && fallback == nil {
		ready = typecheck.TempAt(pos, c.fn, types.Types[types.TUINT64])
		body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, ready, ir.NewZero(pos, ready.Type()))))
	}
	var tag ir.Node
	for _, cc := range sel.Cases {
		if cc == fallback {
			continue
		}
		var transfer, channel, value ir.Node
		var deadline *ir.Name
		if call, timer := selectTimer(cc), c.timers.selected(cc); call != nil || timer.slot != nil {
			if count == 1 && fallback == nil && !borrowed {
				transfer = cc.Comm.(*ir.AssignListStmt).Rhs[0]
			} else {
				// Start the clock at operand evaluation. Probe all
				// deadlines together after the channel probes have
				// returned a parallel worker to the scheduler.
				if slot := timer.slot; slot != nil {
					if timer.persistent {
						if timer.gate != nil {
							if !c.shared[timer.gate] {
								reject(cc, "deadline requires a checked parent signal")
								return sel
							}
							channel = timer.gate
						}
						// A closed signal stays ready. The scheduler
						// receives a copy, never a reference to its slot.
						deadline = typecheck.TempAt(cc.Pos(), c.fn, slot.Type())
						body.Append(timerStore(cc.Pos(), deadline, slot))
					} else {
						deadline = slot
						transfer = timerStore(cc.Pos(), slot, timerOff(cc.Pos()))
					}
				} else {
					arg, _ := call.Args[0].(*ir.Name)
					deadline = c.deadlines[arg]
					if deadline == nil {
						deadline = typecheck.TempAt(cc.Pos(), c.fn, types.Types[types.TUINT64])
						body.Append(c.startDeadline(deadline, call.Args[0]))
					}
				}
				if now == nil {
					now = typecheck.TempAt(pos, c.fn, deadline.Type())
					read := typecheck.Call(pos, typecheck.LookupRuntime("ownershipDeadline"), ir.Nodes{ir.NewInt(pos, 0)}, false)
					deadlines.Append(typecheck.Stmt(ir.NewAssignStmt(pos, now, read)))
				}
			}
		} else {
			transfer, channel, value = c.selectCase(cc, &body)
			if transfer == nil {
				return sel
			}
		}
		if count == 1 && fallback == nil && !borrowed {
			cases = append(cases, ir.NewCaseStmt(cc.Pos(), nil, append(ir.Nodes{transfer}, cc.Body...)))
			continue
		}
		handle := func() ir.Node {
			if channel == nil {
				return ir.NewNilExpr(cc.Pos(), types.Types[types.TUNSAFEPTR])
			}
			return typecheck.ConvNop(channel, types.Types[types.TUNSAFEPTR])
		}
		var test ir.Node
		checks := &probes
		if deadline != nil {
			test = ir.NewBinaryExpr(cc.Pos(), ir.OLE, deadline, now)
			if channel != nil {
				// Probe the parent before sampling the common clock.
				// The case gets one readiness bit even if both are ready.
				closed := typecheck.TempAt(cc.Pos(), c.fn, types.Types[types.TBOOL])
				check := typecheck.Call(cc.Pos(), typecheck.LookupRuntime("ownershipChanReady"), ir.Nodes{handle(), ir.NewBool(cc.Pos(), false)}, false)
				probes.Append(typecheck.Stmt(ir.NewAssignStmt(cc.Pos(), closed, check)))
				test = ir.NewLogicalExpr(cc.Pos(), ir.OOROR, closed, test)
			}
			checks = &deadlines
		} else {
			test = typecheck.Call(cc.Pos(), typecheck.LookupRuntime("ownershipChanReady"), ir.Nodes{handle(), ir.NewBool(cc.Pos(), value != nil)}, false)
		}
		var label ir.Node
		if ready == nil {
			tag = typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
			checks.Append(typecheck.Stmt(ir.NewAssignStmt(pos, tag, test)))
			label = ir.NewBool(pos, true)
		} else {
			// The same channel can occur multiple times. Number the
			// cases, not the distinct channels, to preserve their odds.
			i := len(cases)
			bit := ir.NewBasicLit(cc.Pos(), ready.Type(), constant.MakeUint64(1<<i))
			set := ir.NewAssignStmt(cc.Pos(), ready, ir.NewBinaryExpr(cc.Pos(), ir.OOR, ready, bit))
			checks.Append(typecheck.Stmt(ir.NewIfStmt(cc.Pos(), test, ir.Nodes{set}, nil)))
			label = ir.NewInt(cc.Pos(), int64(i))
			if fallback == nil {
				// Until a winner is claimed a pointer remains owned by
				// its sending frame. A losing arm never moves it.
				var payload ir.Node = ir.NewNilExpr(cc.Pos(), types.Types[types.TUNSAFEPTR])
				word := value
				if value != nil && fixedSlice(value.Type()) {
					payload = c.sliceSendCall(cc.Comm.(*ir.SendStmt), sliceTransferOwner(value), "ownershipOfferSlice")
					word = nil
				} else if value != nil && value.Type().IsPtr() {
					payload = typecheck.ConvNop(value, types.Types[types.TUNSAFEPTR])
					word = nil
				}
				if deadline != nil {
					word = deadline
				} else {
					word = c.exchangeWord(cc.Pos(), word)
				}
				args := ir.Nodes{handle(), ir.NewInt(cc.Pos(), int64(i)), ir.NewBool(cc.Pos(), value != nil), word, payload}
				register.Append(typecheck.Call(cc.Pos(), typecheck.LookupRuntime("ownershipRegister"), args, false))
			}
		}
		arm := cc.Body
		if transfer != nil {
			arm = append(ir.Nodes{transfer}, arm...)
		}
		cases = append(cases, ir.NewCaseStmt(cc.Pos(), ir.Nodes{label}, arm))
	}
	body = append(body, probes...)
	body = append(body, deadlines...)
	if ready != nil {
		tag = typecheck.TempAt(pos, c.fn, types.Types[types.TINT])
		choose := typecheck.Call(pos, typecheck.LookupRuntime("ownershipChoose"), ir.Nodes{ready}, false)
		pick := typecheck.Stmt(ir.NewAssignStmt(pos, tag, choose))
		if fallback != nil {
			body.Append(pick)
		} else {
			// Only the no-ready edge can suspend. Before returning to
			// user code, discharge all outstanding owners on cancellation.
			await := typecheck.Call(pos, typecheck.LookupRuntime("ownershipAwait"), nil, false)
			wait := append(register, c.checkedExchange(pos, tag, await)...)
			none := ir.NewBinaryExpr(pos, ir.OEQ, ready, ir.NewZero(pos, ready.Type()))
			body.Append(typecheck.Stmt(ir.NewIfStmt(pos, none, wait, ir.Nodes{pick})))
		}
	}
	// A switch preserves break and joins the live owners from every
	// continuing case. Only the selected arm performs a transfer.
	if fallback != nil {
		cases = append(cases, ir.NewCaseStmt(fallback.Pos(), nil, fallback.Body))
	} else {
		// Both Choose and Await return a valid ordinal. An explicit
		// default keeps the ownership join exhaustive.
		cases[len(cases)-1].List = nil
	}
	sw := ir.NewSwitchStmt(pos, tag, cases)
	sw.Label = sel.Label
	typecheck.Stmt(sw)
	c.switchStmt(sw)
	if len(register) != 0 && base.Errors() == 0 {
		c.auditSelect(sel, register, sw)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(body, sw)))
}

// selectCase saves any send operand now and returns the communication
// for the selected arm, the channel, and the saved send value.
func (c *checker) selectCase(active *ir.CommClause, body *ir.Nodes) (ir.Node, ir.Node, ir.Node) {
	var transfer, channel ir.Node
	var value ir.Node
	switch comm := active.Comm.(type) {
	case *ir.SendStmt:
		channel = comm.Chan
		if !c.shared[channel] || len(comm.Init()) != 0 {
			reject(comm, "select requires a direct send on the shared channel")
			return nil, nil, nil
		}
		if fixedSlice(channel.Type().Elem()) {
			p := sliceTransferOwner(comm.Value)
			if p == nil || !c.sliceHeader(comm.Value, p) || c.frame[p] == nil || c.growing[p] == nil || c.live[p] <= 0 || !types.Identical(channel.Type().Elem(), p.Type()) {
				reject(comm, "select send requires a live slice owner")
				return nil, nil, nil
			}
			return comm, channel, comm.Value
		}
		if channel.Type().Elem().IsPtr() {
			// The slot is stable throughout evaluation. The normal send
			// check in the selected arm proves the move and handles
			// cancellation before allowing any user code to execute.
			if sentOwner(c.fn, comm) == nil {
				reject(comm, "pointer send requires a named heap owner")
				return nil, nil, nil
			}
			return comm, channel, comm.Value
		}
		// Go evaluates the send expression even if default wins.
		c.wordOperand(comm.Value)
		saved := typecheck.TempAt(comm.Pos(), c.fn, comm.Value.Type())
		body.Append(typecheck.Stmt(ir.NewAssignStmt(comm.Pos(), saved, comm.Value)))
		comm.Value = saved
		value = saved
		transfer = comm
	case *ir.AssignStmt:
		recv, ok := comm.Y.(*ir.UnaryExpr)
		if !ok || recv.Op() != ir.ORECV || !c.shared[recv.X] || !fixedSlice(recv.Type()) {
			reject(comm, "select requires a shared slice channel")
			return nil, nil, nil
		}
		active.Comm = ir.Copy(comm)
		return comm, recv.X, nil
	case *ir.AssignListStmt:
		if comm.Op() != ir.OSELRECV2 || len(comm.Lhs) != 2 || len(comm.Rhs) != 1 {
			reject(comm, "select requires a channel receive")
			return nil, nil, nil
		}
		recv, ok := comm.Rhs[0].(*ir.UnaryExpr)
		if !ok || recv.Op() != ir.ORECV || !c.shared[recv.X] || !handoffElement(recv.Type()) {
			reject(comm, "select requires a named destination on the shared channel")
			return nil, nil, nil
		}
		// A receive destination is evaluated only in the winning arm.
		// Keep the store and any exceptional exit out of the probes.
		if !comm.Def && len(comm.Init()) == 0 && ir.IsBlank(comm.Lhs[1]) {
			as := ir.NewAssignStmt(comm.Pos(), comm.Lhs[0], recv)
			if receiveIndex(as) != nil {
				return typecheck.Stmt(as), recv.X, nil
			}
		}
		dst, named := comm.Lhs[0].(*ir.Name)
		if !named || !ir.IsBlank(dst) && !types.Identical(dst.Type(), recv.Type()) {
			reject(comm, "select requires a named destination on the shared channel")
			return nil, nil, nil
		}
		if pair := selectedPair(active); pair != nil {
			// Record the source channel and final bindings for the
			// independent transfer audit. Restore the frontend's ordinary
			// comma-ok form only in the winning arm.
			source := ir.Copy(comm).(*ir.AssignListStmt)
			source.Lhs = pair.Lhs
			active.Comm = source
			active.Body = active.Body[1:]
			comm.SetOp(ir.OAS2RECV)
			pair.Rhs[0].(*ir.ConvExpr).SetInit(ir.Nodes{comm})
			return pair, recv.X, nil
		}
		if recv.Type().IsPtr() {
			if !comm.Def && ir.IsBlank(dst) && ir.IsBlank(comm.Lhs[1]) && len(comm.Init()) == 0 && len(recv.Init()) == 0 {
				return recv, recv.X, nil
			}
			if !comm.Def || ir.IsBlank(dst) || !ir.IsBlank(comm.Lhs[1]) || len(recv.Init()) != 0 {
				reject(comm, "pointer receive requires a fresh local owner")
				return nil, nil, nil
			}
			for _, n := range comm.Init() {
				if d, ok := n.(*ir.Decl); !ok || d.X != dst || len(n.Init()) != 0 {
					reject(n, "unsupported pointer receive initializer")
					return nil, nil, nil
				}
			}
		}
		channel = recv.X
		if !ir.IsBlank(comm.Lhs[1]) {
			// commaReceive replaces the RHS in place. Preserve the
			// source channel for the audit after switch lowering.
			active.Comm = ir.Copy(comm)
			comm.SetOp(ir.OAS2RECV)
			transfer = comm
			break
		}
		as := ir.NewAssignStmt(comm.Pos(), dst, recv)
		as.SetInit(ir.TakeInit(comm))
		as.Def = comm.Def
		if as.Def && !ir.IsBlank(dst) {
			dst.Defn = as
		}
		transfer = typecheck.Stmt(as)
	default:
		reject(active, "unsupported select operation")
		return nil, nil, nil
	}
	return transfer, channel, value
}
