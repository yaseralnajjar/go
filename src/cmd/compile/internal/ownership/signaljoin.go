// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A completion message orders earlier channel operations before its
// receiver. It does not prove the sender has exited or run its defers.
// Each consumer must specify which operations precede the signal.
type signalGroup struct {
	receives, launches int64
	sites              []*ir.GoDeferStmt
	waits              []int
	declared           bool
}

// Find parameters whose every occurrence sends a terminal signal.
// Walk back from all operations requiring an open channel. A send
// reached by that walk cannot signal completion, including when a
// backedge can execute the same send twice.
func (flows channelFlows) terminalSignals(fn *ir.Func, shared bool, forwards int) ir.NameSet {
	if !concreteBody(fn) {
		return nil
	}
	uses := flows[fn]
	if uses == nil {
		uses = channelUses(fn)
		flows[fn] = uses
	}
	events := make(map[ir.Node]*flowPoint)
	for _, u := range uses {
		for _, op := range u.open {
			events[op] = nil
		}
	}
	// Every protected access lies before a matching unlock. For a
	// shared borrow, include those releases in the backward walk.
	// A completion before a later section cannot restore exclusivity.
	if shared && ir.Any(fn, func(n ir.Node) bool {
		if _, op := mutexCall(n); op == "Unlock" || op == "RUnlock" {
			events[n] = nil
		}
		return n.Op() == ir.ODEFER
	}) {
		return nil
	}
	g := newForwardGraph()
	g.forward.events = events
	g.list(fn.Body, nil, flowTargets{})
	if !g.valid {
		return nil
	}
	var work []*flowPoint
	for _, p := range events {
		if p == nil {
			return nil
		}
		work = append(work, p.pred...)
	}
	// The function name cannot be redefined in its own body.
	walkLive(fn.Nname, work, func(*flowPoint) bool { return true })
	refs := channelReferences(fn)
	var terminal ir.NameSet
	for ch, u := range uses {
		if ch.Class != ir.PPARAM || ch.Curfn != fn || ch.Addrtaken() || len(u.open)+forwards != refs[ch] || !u.sends || u.invalid {
			continue
		}
		valid := true
		for _, op := range u.open {
			p := events[op]
			if op.Op() != ir.OSEND || g.forward.stmt[p] != op || p.seen == fn.Nname {
				valid = false
				break
			}
		}
		if valid {
			terminal.Add(ch)
		}
	}
	return terminal
}

// Each forwarded handle accounts for one syntactic reference in the
// parent at every child site. A signal joins the whole tree only when
// every child forwards it under the same contract. The child plan
// verifies handle identity, order and execution bounds independently.
func (flows channelFlows) treeSignals(children map[*ir.Func]childLaunch) map[*ir.Func]ir.NameSet {
	terminal := make(map[*ir.Func]ir.NameSet)
	for _, fn := range childOrder(children) {
		plan := children[fn]
		set := flows.terminalSignals(fn, false, len(plan.sites))
		handles := workerHandles(fn)
		for _, edge := range plan.sites {
			target := edge.target.Func
			signals, seen := terminal[target]
			if !seen {
				signals = flows.terminalSignals(target, false, 0)
				terminal[target] = signals
			}
			for i, param := range workerHandles(target) {
				ch, _ := param.Nname.(*ir.Name)
				if !signals.Has(ch) {
					x, _ := handles[i].Nname.(*ir.Name)
					delete(set, x)
				}
			}
		}
		terminal[fn] = set
	}
	return terminal
}

// A single-operation range contributes its proven trip count. The
// only initializers allowed here declare the range variables.
func signalOperation(stmt ir.Node) (ir.Node, int64) {
	if loop, ok := stmt.(*ir.RangeStmt); ok {
		if loop.X == nil || len(loop.Body) != 1 {
			return nil, 0
		}
		for _, init := range loop.Init() {
			decl, ok := init.(*ir.Decl)
			if !ok || decl.Op() != ir.ODCL || len(decl.Init()) != 0 || decl.X != loop.Key && decl.X != loop.Value {
				return nil, 0
			}
		}
		count := workerIterations(loop)
		if count < 1 || count > maxTasks {
			return nil, 0
		}
		return loop.Body[0], count
	}
	return stmt, 1
}

// A private channel is created empty, and only these workers can write
// to it. Each can send at most once. Receiving one message per launch
// proves every sender passed its last operation requiring an open channel.
// A path that never sends cannot satisfy the wait.
func (flows channelFlows) signalJoins(main *ir.Func, joins channelJoins, shared bool, excluded ir.NameSet, children map[*ir.Func]childLaunch) channelJoins {
	groups := make(map[*ir.Name]*signalGroup)
	for i, stmt := range main.Body {
		op, n := signalOperation(stmt)
		recv, ok := op.(*ir.UnaryExpr)
		if !ok || recv.Op() != ir.ORECV || len(recv.Init()) != 0 {
			continue
		}
		done, ok := recv.X.(*ir.Name)
		if !ok || excluded.Has(done) || done.Class != ir.PAUTO || done.Curfn != main || done.Addrtaken() || done.IsClosureVar() || !wordValue(done.Type().Elem()) {
			continue
		}
		as, ok := done.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != done || !simpleDefinition(as, done) || as.Y == nil || as.Y.Op() != ir.OMAKECHAN {
			continue
		}
		p := groups[done]
		if p == nil {
			p = new(signalGroup)
			groups[done] = p
		}
		p.receives += n
		p.waits = append(p.waits, i)
	}
	if len(groups) == 0 {
		return joins
	}
	refs := channelReferences(main)
	terminal := flows.treeSignals(children)
	for i, stmt := range main.Body {
		if as, ok := stmt.(*ir.AssignStmt); ok {
			x, _ := as.X.(*ir.Name)
			if p := groups[x]; p != nil && x.Defn == as && len(as.Init()) == 1 && i < p.waits[0] {
				p.declared = true
			}
			continue
		}
		op, n := signalOperation(stmt)
		launch, ok := op.(*ir.GoDeferStmt)
		if !ok || launch.Op() != ir.OGO {
			continue
		}
		fn := directTarget(launch.Call)
		if !handoffWorker(fn) {
			continue
		}
		args := launch.Call.(*ir.CallExpr).Args
		if len(args) != fn.Type().NumParams() {
			continue
		}
		// A skipped launch or a branch without a signal leaves the
		// drain incomplete. Reaching the close requires every potential
		// sender to have signaled exactly once, including all descendants.
		if children[fn].stream {
			continue // A fixed drain cannot account for an open-ended stream.
		}
		n *= 1 + children[fn].count
		for j, arg := range args {
			p := groups[workerChannel(arg)]
			if p == nil || i >= p.waits[0] || n > maxTasks-p.launches {
				continue
			}
			set, seen := terminal[fn]
			if !seen {
				set = flows.terminalSignals(fn, shared, 0)
				terminal[fn] = set
			}
			param, _ := fn.Type().Param(j).Nname.(*ir.Name)
			if set.Has(param) {
				p.sites = append(p.sites, launch)
				p.launches += n
			}
		}
	}
	for done, p := range groups {
		// Count syntactic uses separately from dynamic executions. Each
		// loop contributes one reference but can send or receive many times.
		if !p.declared || refs[done] != 2+len(p.sites)+len(p.waits) || p.launches != p.receives {
			continue
		}
		if joins == nil {
			joins = make(channelJoins)
		}
		end := joinPoint{tree: true, at: p.waits[len(p.waits)-1], earlier: p.waits[:len(p.waits)-1]}
		for _, site := range p.sites {
			if old, ok := joins[site]; !ok || old.waiter == nil && end.at < old.at {
				joins[site] = end
			}
		}
	}
	return joins
}
