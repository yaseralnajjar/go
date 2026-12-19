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

func planChannel(funcs []*ir.Func, tasks *taskChecks) channelProtocol {
	if base.Ctxt.Pkgpath == "main" {
		for _, fn := range funcs {
			if fn.Sym().Name == "main" && concreteBody(fn) {
				return mainProtocol(fn, tasks)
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
	return typecheck.Call(n.Pos(), typecheck.LookupRuntime("ownershipClose"), ir.Nodes{ch, ir.NewBool(n.Pos(), n.X.Type().Elem().IsPtr())}, false)
}

// A close takes effect after a direct call or on exit for a defer.
// Launching a closer gives it the right to close immediately, so in
// the caller even the launch statement is part of the restricted suffix.
type closeSite struct {
	call  *ir.UnaryExpr
	at    int // statement that must follow all required joins
	after ir.Nodes
}

// Only a top-level close can establish a boundary here. The statement
// checker rejects any other close because it is absent from the plan.
func findClose(body ir.Nodes, ch *ir.Name) (closeSite, bool) {
	var site closeSite
	for i, stmt := range body {
		end, deferred := channelClose(stmt)
		if end == nil || end.X != ch {
			continue
		}
		if site.call != nil {
			return closeSite{}, false
		}
		site.call, site.at = end, i
		if !deferred {
			site.after = body[i+1:]
		}
	}
	return site, true
}

// A single pointer receive assumes a non-nil owner. A range or guarded
// pair checks for closure first. Word receives can use the zero value.
func channelAccess(fn *ir.Func, body ir.Nodes, ch *ir.Name) (sends, needsOpen bool) {
	for _, stmt := range body {
		if sendsTo(stmt, ch) {
			return true, true
		}
	}
	return false, ch.Type().Elem().IsPtr() && receivesFrom(fn, body, ch)
}

// A worker may need the channel to stay open even if it never sends.
// Conversely, a lifted bidirectional capture may only drain the channel.
type channelEndpoint struct {
	close     *ir.UnaryExpr
	drain     *ir.Name
	needsOpen bool
}

func workerEndpoint(fn *ir.Func, param *types.Field) (channelEndpoint, bool) {
	ch, _ := param.Nname.(*ir.Name)
	if !concreteBody(fn) || ch == nil {
		// Assume every operation permitted by the parameter type.
		open := param.Type.ChanDir() != types.Crecv || param.Type.Elem().IsPtr()
		return channelEndpoint{needsOpen: open}, true
	}
	site, ok := findClose(fn.Body, ch)
	if !ok {
		return channelEndpoint{}, false
	}
	if site.call != nil {
		_, needsOpen := channelAccess(fn, site.after, ch)
		return channelEndpoint{close: site.call}, !needsOpen
	}
	sends, needsOpen := channelAccess(fn, fn.Body, ch)
	end := channelEndpoint{needsOpen: needsOpen}
	if !sends {
		end.drain = ch
	}
	return end, true
}

func mainProtocol(main *ir.Func, tasks *taskChecks) channelProtocol {
	joins := tasks.channelJoins(main)
	plan := channelProtocol{drains: make(map[ir.Node]bool)}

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
			last := joins.end(launch, index, len(main.Body))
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
				end, ok := workerEndpoint(worker, param)
				if !ok {
					return true
				}
				if end.close != nil {
					// Only a single, top-level launch can take over closing.
					if launch != stmt || u.closer.call != nil {
						return true
					}
					u.closer = closeSite{end.close, index, main.Body[index:]}
				}
				if end.needsOpen {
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
		site, ok := findClose(main.Body, ch)
		if !ok || site.call != nil && u.closer.call != nil {
			return channelProtocol{}
		}
		if site.call == nil {
			site = u.closer
		}
		if site.call == nil {
			continue
		}
		// Even a deferred close needs all joins before registration.
		// An earlier exit could otherwise run it with a live sender.
		for _, join := range u.required {
			if !join.before(site.at, main.Body[site.at]) {
				return channelProtocol{}
			}
		}
		if _, needsOpen := channelAccess(main, site.after, ch); needsOpen {
			return channelProtocol{}
		}
		if plan.closes == nil {
			plan.closes = make(map[*ir.UnaryExpr]bool)
		}
		plan.closes[site.call] = true
		plan.drains[ch] = true
	}
	return plan
}

// Inspect each concrete body before rewriting range statements. Aliases
// and captures of channel handles are rejected by finishChannels.
func receivesFrom(fn *ir.Func, body ir.Nodes, channel ir.Node) bool {
	var single func(ir.Node, ir.Node) bool
	single = func(n, parent ir.Node) bool {
		if recv, ok := n.(*ir.UnaryExpr); ok && recv.Op() == ir.ORECV && recv.X == channel {
			if len(recv.Init()) == 0 {
				if statementSlot(parent, recv) != nil {
					return false
				}
				switch as := parent.(type) {
				case *ir.AssignStmt:
					if as.Y == recv && ir.IsBlank(as.X) && len(as.Init()) == 0 {
						return false
					}
				case *ir.AssignListStmt:
					if as.Op() == ir.OSELRECV2 && len(as.Lhs) == 2 && ir.IsBlank(as.Lhs[0]) && ir.IsBlank(as.Lhs[1]) && len(as.Init()) == 0 {
						return false
					}
				}
			}
			return true
		}
		if optionalReceive(n) != nil {
			return false
		}
		if cc, ok := n.(*ir.CommClause); ok && selectedPair(cc) != nil {
			// Only the verified communication is optional. Inspect all
			// following uses, including another receive in this arm.
			for _, stmt := range cc.Body[1:] {
				if single(stmt, cc) {
					return true
				}
			}
			return false
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return single(child, n) })
	}
	for _, stmt := range body {
		if single(stmt, fn) {
			return true
		}
	}
	return false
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
func frameReceive(as *ir.AssignListStmt) *ir.UnaryExpr {
	if as.Op() != ir.OAS2 || len(as.Lhs) != 2 || len(as.Rhs) != 2 {
		return nil
	}
	recv := receiveTemporaries(as, nil)
	if recv == nil || !wordValue(recv.Type()) {
		return nil
	}
	if as.Def {
		if !receiveBindings(as, recv, false) {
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
