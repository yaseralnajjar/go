// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"internal/abi/ownershipabi"
)

// Identify a unique closer per channel before lowering the launches.
// Either main owns the send end and all workers are receive-only, or a
// single worker closes as its final statement and main never sends.
// finishChannels rejects aliases and operations through them.
type channelProtocol struct {
	closes map[*ir.UnaryExpr]bool
	drains map[ir.Node]bool // main may drain these channels
}

func planChannel(funcs []*ir.Func) channelProtocol {
	if base.Ctxt.Pkgpath == "main" {
		for _, fn := range funcs {
			if fn.Sym().Name == "main" && concreteBody(fn) {
				return mainProtocol(fn)
			}
		}
	}
	return channelProtocol{}
}

func sendsTo(n ir.Node, ch *ir.Name) bool {
	return ir.Any(n, func(n ir.Node) bool {
		send, ok := n.(*ir.SendStmt)
		return ok && send.Chan == ch
	})
}

func mainProtocol(main *ir.Func) channelProtocol {
	// Collect all send capabilities before certifying any close. A worker
	// body can be reached by several launches with different bindings. If
	// one binding cannot authorize its close, the entire plan is invalid.
	type uses struct {
		senders int
		end     *ir.UnaryExpr
	}
	channels := make(map[*ir.Name]*uses)
	for _, stmt := range main.Body {
		bad := ir.Any(stmt, func(n ir.Node) bool {
			launch, ok := n.(*ir.GoDeferStmt)
			if !ok || launch.Op() != ir.OGO {
				return false
			}
			worker := directTarget(launch.Call)
			if !handoffWorker(worker) {
				return true
			}
			args := launch.Call.(*ir.CallExpr).Args
			if len(args) != worker.Type().NumParams() {
				return true
			}
			for i, param := range worker.Type().Params() {
				if !param.Type.IsChan() {
					break
				}
				ch := workerChannel(args[i])
				if ch == nil {
					return true
				}
				if !scalar(param.Type.Elem()) {
					continue
				}
				u := channels[ch]
				if u == nil {
					if len(channels) >= ownershipabi.MaxChannels {
						return true
					}
					u = new(uses)
					channels[ch] = u
				}
				if param.Type.ChanDir() == types.Crecv {
					continue
				}
				u.senders++
				if !concreteBody(worker) {
					continue
				}
				end, ok := worker.Body[len(worker.Body)-1].(*ir.UnaryExpr)
				if ok && end.Op() == ir.OCLOSE && end.X == param.Nname {
					// A range containing one launch can run many times.
					if launch != stmt || len(end.Init()) != 0 {
						return true
					}
					u.end = end
				}
			}
			return false
		})
		if bad {
			return channelProtocol{}
		}
	}

	var plan channelProtocol
	for ch, u := range channels {
		end := u.end
		if end != nil && u.senders != 1 {
			return channelProtocol{}
		}
		for _, stmt := range main.Body {
			if end != nil && sendsTo(stmt, ch) {
				return channelProtocol{}
			}
			if close, ok := stmt.(*ir.UnaryExpr); ok && close.Op() == ir.OCLOSE && close.X == ch {
				if end != nil || u.senders != 0 || len(close.Init()) != 0 {
					return channelProtocol{}
				}
				end = close
			}
		}
		if end != nil {
			if plan.closes == nil {
				plan.closes = make(map[*ir.UnaryExpr]bool)
				plan.drains = make(map[ir.Node]bool)
			}
			plan.closes[end] = true
			plan.drains[ch] = true
		}
	}
	return plan
}

// A closed receive and a cancelled goroutine take different exits.
// Neither is allowed to write a range destination. A normal comma-ok
// receive commits both results together, even if their targets coincide.
func (c *checker) receivePair(at, channel ir.Node) (ir.Nodes, ir.Node, *ir.Name) {
	pos := at.Pos()
	ch := typecheck.ConvNop(channel, types.Types[types.TUNSAFEPTR])
	call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipReceive"), ir.Nodes{ch}, false)
	word := typecheck.TempAt(pos, c.fn, types.Types[types.TUINT64])
	ok := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	body := c.checkedExchange(pos, word, call, ok)
	t := channel.Type().Elem()
	var value ir.Node = word
	if t.IsBoolean() {
		value = typecheck.Expr(ir.NewBinaryExpr(pos, ir.ONE, word, ir.NewInt(pos, 0)))
	}
	return body, typecheck.Conv(value, t), ok
}

func (c *checker) commaReceive(n *ir.AssignListStmt, channel ir.Node) ir.Node {
	for _, dst := range n.Lhs {
		x, ok := dst.(*ir.Name)
		if !ok || !ir.IsBlank(x) && !scalar(x.Type()) {
			reject(n, "shared receive requires named scalar destinations")
			return n
		}
		c.write(x)
	}
	body, value, ok := c.receivePair(n, channel)
	var ready ir.Node = ok
	if !ir.IsBlank(n.Lhs[1]) {
		ready = typecheck.Conv(ok, n.Lhs[1].Type())
	}
	n.SetOp(ir.OAS2)
	n.Rhs = ir.Nodes{value, ready}
	n.SetTypecheck(0)
	n.SetInit(append(ir.TakeInit(n), body...))
	return typecheck.Stmt(n)
}

// Each continuation either takes a message or waits. This receiver
// cannot replenish the queue itself, so no iteration can spin locally.
func (c *checker) drain(n *ir.RangeStmt) ir.Node {
	if !scalar(n.X.Type().Elem()) || n.Label != nil || n.Value != nil || sendsTo(n, n.X.(*ir.Name)) ||
		!c.protocol.drains[n.X] && n.X.Type().ChanDir() != types.Crecv {
		reject(n, "unsupported range operand for shared channel")
		return n
	}
	pos := n.Pos()
	body, value, ok := c.receivePair(n, n.X)
	done := ir.NewUnaryExpr(pos, ir.ONOT, ok)
	body.Append(ir.NewIfStmt(pos, done, ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}, nil))
	if n.Key != nil && !ir.IsBlank(n.Key) {
		x, named := n.Key.(*ir.Name)
		if !named || x.Addrtaken() || x.IsClosureVar() || !types.Identical(x.Type(), value.Type()) {
			reject(n, "channel range requires a scalar name with no retained address")
			return n
		}
		c.write(x)
		as := ir.NewAssignStmt(pos, x, value)
		if n.Def {
			as.Def = true
			x.Defn = as
		}
		body.Append(as)
	}
	c.loop(n, nil, nil)
	loop := ir.NewForStmt(pos, nil, nil, nil, append(body, n.Body...), false)
	loop.SetInit(ir.TakeInit(n))
	pkg := typecheck.Target
	if pkg.OwnershipDrains == nil {
		pkg.OwnershipDrains = make(map[*ir.ForStmt]bool)
	}
	pkg.OwnershipDrains[loop] = true
	return typecheck.Stmt(loop)
}
