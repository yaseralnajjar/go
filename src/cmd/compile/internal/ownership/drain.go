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
// Main may close or give a worker the right to close once every
// other use that requires an open channel has finished.
// finishChannels rejects aliases and operations through them.
type channelProtocol struct {
	closes map[*ir.UnaryExpr]bool
	drains map[ir.Node]bool // closed handles in main and receive-only worker parameters
}

func planChannel(funcs []*ir.Func, tasks *taskChecks, children map[*ir.Func]childLaunch) channelProtocol {
	if base.Ctxt.Pkgpath == "main" {
		for _, fn := range funcs {
			if fn.Sym().Name == "main" && concreteBody(fn) {
				return mainProtocol(fn, tasks, children)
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

// A deferred close uses the handle evaluated at registration. The
// checker requires an immutable handle and finishChannels verifies that
// no other reference to it can escape.
func channelClose(stmt ir.Node) (end *ir.UnaryExpr, deferred bool) {
	if d, ok := stmt.(*ir.GoDeferStmt); ok {
		if d.Op() != ir.ODEFER || d.DeferAt != nil || len(d.Init()) != 0 {
			return nil, false
		}
		stmt, deferred = d.Call, true
	}
	end, ok := stmt.(*ir.UnaryExpr)
	if !ok || end.Op() != ir.OCLOSE || len(end.Init()) != 0 {
		return nil, false
	}
	return end, deferred
}

func closeShared(n *ir.UnaryExpr) ir.Node {
	ch := typecheck.ConvNop(n.X, types.Types[types.TUNSAFEPTR])
	return typecheck.Call(n.Pos(), typecheck.LookupRuntime("ownershipClose"), ir.Nodes{ch, ir.NewBool(n.Pos(), channelPayload(n.X.Type().Elem()) != 0)}, false)
}

// A single goroutine can close a channel at alternative sites. Every
// join protecting the right to close must precede the earliest site.
// A worker takes this right at launch, including the launch statement
// in the restricted suffix of the caller.
type closeSite struct {
	calls []*ir.UnaryExpr
	at    int
}

// A worker may need the channel to stay open even if it never sends.
// Conversely, a lifted bidirectional capture may only drain the channel.
type channelEndpoint struct {
	closes    []*ir.UnaryExpr
	drain     *ir.Name
	needsOpen bool
}

func (flows channelFlows) workerEndpoint(fn *ir.Func, param *types.Field) (channelEndpoint, bool) {
	ch, _ := param.Nname.(*ir.Name)
	if !concreteBody(fn) || ch == nil {
		// Assume every operation permitted by the parameter type.
		open := param.Type.ChanDir() != types.Crecv || param.Type.Elem().IsPtr()
		return channelEndpoint{needsOpen: open}, true
	}
	u := flows.lookup(fn, ch)
	if u.invalid {
		return channelEndpoint{}, false
	}
	if len(u.closer.calls) != 0 {
		return channelEndpoint{closes: u.closer.calls}, true
	}
	end := channelEndpoint{needsOpen: u.lastOpen != 0}
	if !u.sends {
		end.drain = ch
	}
	return end, true
}

func mainProtocol(main *ir.Func, tasks *taskChecks, children map[*ir.Func]childLaunch) channelProtocol {
	joins, failure := tasks.proveChannelJoins(main)
	if failure != nil {
		failure.report()
		return channelProtocol{}
	}
	if !tasks.verifyCycleChannels(main, joins) {
		reject(main, "repeated workers require stable channels made by main and a private completion drain")
		return channelProtocol{}
	}
	if !tasks.verifyRecordWaits(main, joins) {
		reject(main, "cannot verify shared record replacement after join")
		return channelProtocol{}
	}
	if !tasks.verifyTrees(joins, children) {
		reject(main, "cannot verify nested WaitGroup launches and completion drain")
		return channelProtocol{}
	}
	flows := make(channelFlows)
	plan := channelProtocol{drains: make(map[ir.Node]bool)}
	required, ok := flows.childRequirements(children, plan.drains)
	if !ok {
		return channelProtocol{}
	}

	joins = flows.signalJoins(main, joins, false, nil, children)

	// Collect all send capabilities before certifying any close. A worker
	// body can be reached by several launches with different bindings. If
	// one binding cannot authorize its close, the entire plan is invalid.
	type uses struct {
		closer   closeSite
		required []joinPoint // workers that require an open channel
	}
	channels := make(map[*ir.Name]*uses)
	for index, stmt := range main.Body {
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
			last := joins.end(launch, index, main.Body)
			params := WorkerParams(worker)
			args = args[len(args)-len(params):]
			for i, param := range params {
				if !param.Type.IsChan() {
					continue
				}
				ch := workerChannel(args[i])
				if ch == nil {
					return true
				}
				u := channels[ch]
				if u == nil {
					if len(channels) >= ownershipabi.MaxChannels {
						return true
					}
					u = new(uses)
					channels[ch] = u
				}
				end, ok := flows.workerEndpoint(worker, param)
				if !ok {
					return true
				}
				if len(end.closes) != 0 {
					// Only a single, top-level launch can take over closing.
					if launch != stmt || len(u.closer.calls) != 0 {
						return true
					}
					u.closer = closeSite{end.closes, index}
				}
				if name, _ := param.Nname.(*ir.Name); required.Has(name) && !last.tree {
					// A join of the immediate worker cannot end a child's
					// lifetime. The child can still use the handle at exit.
					u.required = append(u.required, joinPoint{at: len(main.Body)})
				} else if end.needsOpen || required.Has(name) {
					u.required = append(u.required, last)
				}
				if end.drain != nil {
					plan.drains[end.drain] = true
				}
			}
			return false
		})
		if bad {
			return channelProtocol{}
		}
	}

	for ch, u := range channels {
		use := flows.lookup(main, ch)
		if use.invalid || len(u.closer.calls) != 0 && use.lastOpen > u.closer.at {
			return channelProtocol{}
		}
		site := use.closer
		if len(u.closer.calls) != 0 {
			if len(site.calls) != 0 {
				return channelProtocol{}
			}
			site = u.closer
		}
		if len(site.calls) == 0 {
			continue
		}
		// Even a deferred close needs all joins before registration.
		// An earlier exit could otherwise run it with a live sender.
		for _, join := range u.required {
			if !join.before(site.at, main.Body[site.at]) {
				return channelProtocol{}
			}
		}
		if plan.closes == nil {
			plan.closes = make(map[*ir.UnaryExpr]bool)
		}
		for _, call := range site.calls {
			plan.closes[call] = true
		}
		plan.drains[ch] = true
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
	return body, UnpackWord(word, channel.Type().Elem()), ok
}

// The final stores must have no address computations to run before
// the wait. Preserve the parallel assignment even when both results
// name the same destination.
func frameReceive(fn *ir.Func, as *ir.AssignListStmt) *ir.UnaryExpr {
	recv := receiveTemporaries(as, nil)
	if recv == nil || !wordValue(recv.Type()) {
		return nil
	}
	if as.Def {
		if !receiveBindings(as, recv, false) && !receiveLocals(fn, as, recv) {
			return nil
		}
		return recv
	}
	if len(as.Init()) != 0 {
		return nil
	}
	for i, t := range []*types.Type{recv.Type(), types.Types[types.TBOOL]} {
		x, ok := as.Lhs[i].(*ir.Name)
		if !ok || !ir.IsBlank(x) && !types.Identical(x.Type(), t) {
			return nil
		}
	}
	return recv
}

func (c *checker) commaReceive(n *ir.AssignListStmt, channel ir.Node) ir.Node {
	for _, dst := range n.Lhs {
		x, ok := dst.(*ir.Name)
		if !ok || !ir.IsBlank(x) && !wordValue(x.Type()) {
			reject(n, "shared receive requires named value destinations")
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
	if len(c.frame) == 0 {
		n.SetInit(append(ir.TakeInit(n), body...))
		return typecheck.Stmt(n)
	}
	// Keep cancellation as an explicit control-flow edge, just like a
	// one-value exchange. Only the success path writes the destinations.
	body = append(ir.TakeInit(n), body...)
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), append(body, typecheck.Stmt(n))))
}

// Each continuation either takes a message or waits. This receiver
// cannot replenish the queue itself, so no iteration can spin locally.
func (c *checker) drain(n *ir.RangeStmt) ir.Node {
	if !handoffElement(n.X.Type().Elem()) || n.Label != nil || n.Value != nil || sendsTo(n, n.X.(*ir.Name)) ||
		!c.protocol.drains[n.X] && n.X.Type().ChanDir() != types.Crecv {
		reject(n, "unsupported range operand for shared channel")
		return n
	}
	if n.X.Type().Elem().IsPtr() {
		return c.drainPointers(n)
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
	return drainLoop(n, append(body, n.Body...))
}

// Give each iteration its own receive declaration. The same move and
// cleanup rules as a direct receive then apply across break, continue,
// return, a subsequent send and worker cancellation.
func (c *checker) drainPointers(n *ir.RangeStmt) ir.Node {
	if n.Key == nil || ir.IsBlank(n.Key) {
		recv := c.discardPointer(n, n.X)
		c.loop(n, nil, nil)
		return drainLoop(n, append(ir.Nodes{recv}, n.Body...))
	}
	x, ok := n.Key.(*ir.Name)
	if !ok || !n.Def || x.Addrtaken() || x.IsClosureVar() || x.Defn != n ||
		x.Curfn != c.fn || !types.Identical(x.Type(), n.X.Type().Elem()) {
		reject(n, "pointer channel range requires a fresh local owner")
		return n
	}
	pos := n.Pos()
	recv := ir.NewAssignStmt(pos, x, ir.NewUnaryExpr(pos, ir.ORECV, n.X))
	recv.Def = true
	x.Defn = recv
	recv.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
	n.Body = append(ir.Nodes{typecheck.Stmt(recv)}, n.Body...)
	outer := c.rangeReceive
	c.rangeReceive = recv
	c.loop(n, nil, nil)
	c.rangeReceive = outer
	return drainLoop(n, n.Body)
}

func drainLoop(n *ir.RangeStmt, body ir.Nodes) ir.Node {
	loop := ir.NewForStmt(n.Pos(), nil, nil, nil, body, false)
	loop.SetInit(ir.TakeInit(n))
	pkg := typecheck.Target
	if pkg.OwnershipDrains == nil {
		pkg.OwnershipDrains = make(map[*ir.ForStmt]bool)
	}
	pkg.OwnershipDrains[loop] = true
	return typecheck.Stmt(loop)
}
