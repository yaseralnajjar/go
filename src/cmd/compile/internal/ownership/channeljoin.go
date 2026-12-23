// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A complete drain orders the waiter after the producers. If another
// goroutine waits, only that goroutine can use the ordering.
type joinPoint struct {
	result *ir.AssignStmt // checked receive carrying both a task result and its completion
	cycle  *ir.RangeStmt  // a synchronous drain inside this enclosing range
	first  int            // first launch within the cycle
	phase  *taskCycle     // exact publication interval within the enclosing range
	tree   bool           // includes the effects of all descendant workers
	at     int
	// A drain split over several statements also needs every earlier
	// receive to establish the last event as a lifetime boundary.
	earlier []int
	waiter  *ir.GoDeferStmt // nil for a synchronous wait in main
}

type channelJoins map[*ir.GoDeferStmt]joinPoint

func (joins channelJoins) end(site *ir.GoDeferStmt, launch int, body ir.Nodes) joinPoint {
	if wait, ok := joins[site]; ok {
		// Only the enclosing range can summarize a launch and its
		// drain at the same index. Its exit orders later statements,
		// never another operation in this iteration.
		if wait.cycle == nil && wait.at > launch ||
			wait.cycle != nil && wait.at == launch && body[launch] == wait.cycle {
			return wait
		}
	}
	return joinPoint{at: len(body)}
}

func (j joinPoint) before(at int, stmt ir.Node) bool {
	if j.waiter != nil {
		return j.at == at && stmt == j.waiter
	}
	return j.at < at
}

type joinPhase struct {
	count    completionCount
	sites    []*ir.GoDeferStmt
	declared bool
	wait     *ir.RangeStmt
	end      joinPoint
	receiver *ir.Name
	invalid  bool
}

// Count uses independently of the protocol, including hidden operands.
// Matching the declaration, definition and each classified occurrence
// to this total excludes aliases and unaccounted senders.
func channelReferences(fn *ir.Func) map[*ir.Name]int {
	refs := make(map[*ir.Name]int)
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && x.Type() != nil && x.Type().IsChan() {
			refs[x]++
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	ir.DoChildrenWithHidden(fn, visit)
	return refs
}

// Verify the lowered program before using Wait to shorten a channel
// lifetime. The private name may occur only in its declaration and
// definition, once per launch site, and once in the final receive or
// the argument of the unique waiter.
// Split batches use several drains and cannot establish a close right here.
func (tasks *taskChecks) proveChannelJoins(main *ir.Func) (channelJoins, *phaseFailure) {
	if len(tasks.waits) == 0 {
		return nil, nil
	}
	phases := make(map[*ir.Name]*joinPhase)
	for _, done := range tasks.waits {
		if done == nil {
			return nil, nil
		}
		phases[done] = new(joinPhase)
	}
	refs := channelReferences(main)
	bounds := checker{fn: main}
	for i, n := range main.Body {
		bounds.launchGuard(n)
		if as, ok := n.(*ir.AssignStmt); ok {
			x, _ := as.X.(*ir.Name)
			if p := phases[x]; p != nil && x.Defn == as {
				p.declared = true
			}
		}
		if done := tasks.waits[n]; done != nil {
			p := phases[done]
			w, ok := n.(*ir.RangeStmt)
			if !ok || p.wait != nil || p.count.limit == 0 {
				p.invalid = true
				continue
			}
			p.wait, p.receiver, p.end = w, done, joinPoint{at: i}
			continue
		}
		loop, ranged := n.(*ir.RangeStmt)
		if schedule, ok := tasks.cycles[loop]; ok {
			// Only a complete schedule can retire a worker before the
			// backedge. Preserve the individual phase for parent loans.
			proofs, failure := schedule.prove(loop, tasks, &bounds)
			if failure != nil {
				return nil, failure
			}
			for _, proof := range proofs {
				cycle := proof.taskCycle
				if len(cycle.active) == 1 {
					if _, roots := tasks.workerLaunch(cycle.active[0]); tasks.batches[roots] != nil {
						continue
					}
				}
				p := phases[cycle.done]
				if p == nil || p.wait != nil {
					return nil, nil
				}
				for _, n := range cycle.active {
					for launch, inner := range tasks.launchesIn(n) {
						if !p.add(tasks, cycle.done, launch, inner, proof.bounds) {
							p.invalid = true
							break
						}
					}
				}
				p.wait, p.receiver, p.end = cycle.wait, cycle.done, joinPoint{at: i, cycle: loop, phase: cycle, first: proof.first}
			}
			continue
		}
		for spawn, loop := range tasks.launchesIn(n) {
			if waits := tasks.waiters[spawn]; len(waits) != 0 {
				if ranged || tasks.launches[spawn] != nil {
					return nil, nil
				}
				// Match the entire prefix. A statement before any drain
				// could use a channel while its producers are still active.
				for k, w := range waits {
					done := tasks.waits[w]
					p := phases[done]
					if p == nil || p.wait != nil || p.count.limit == 0 {
						return nil, nil
					}
					x := completionParam(spawn, done, 1)
					if x == nil || k >= len(x.Curfn.Body) || x.Curfn.Body[k] != w {
						return nil, nil
					}
					p.wait, p.receiver, p.end = w, x, joinPoint{at: i, waiter: spawn}
				}
				continue
			}
			done := tasks.launches[spawn]
			if p := phases[done]; p != nil && !p.add(tasks, done, spawn, loop, &bounds) {
				p.invalid = true
			}
		}
	}
	joins := make(channelJoins)
	for done, p := range phases {
		if refs[done] == len(p.sites)+3 && p.complete(tasks, done) {
			for _, site := range p.sites {
				end := p.end
				end.tree = tasks.trees[site] != 0
				joins[site] = end
			}
		}
	}
	return joins, nil
}

// A queue can own messages across iterations. Its storage belongs to
// main, independent of the workers and their reusable capture slots.
// Require a dominating, immutable construction and a verified private
// drain for each launch using such a queue. No group's completion
// channel may double as a data channel. finishChannels checks all other
// uses, and validChannels checks slot identity after lowering.
func (tasks *taskChecks) verifyCycleChannels(main *ir.Func, joins channelJoins) bool {
	if len(tasks.cycles) == 0 {
		return true
	}
	var private ir.NameSet
	for _, done := range tasks.waits {
		private.Add(done)
	}
	writes := indexOracle(main)
	var queues ir.NameSet
	for at, stmt := range main.Body {
		if as, ok := stmt.(*ir.AssignStmt); ok && as.Def && as.Y != nil && as.Y.Op() == ir.OMAKECHAN {
			if x, ok := as.X.(*ir.Name); ok && x.Curfn == main && x.Class == ir.PAUTO &&
				x.Defn == as && !private.Has(x) && !x.Addrtaken() && !x.IsClosureVar() &&
				simpleDefinition(as, x) && !writes().Reassigned(x) {
				queues.Add(x)
			}
		}
		outer, _ := stmt.(*ir.RangeStmt)
		schedule := tasks.cycles[outer]
		for k := range schedule {
			cycle := &schedule[k]
			for _, n := range cycle.active {
				for site := range tasks.launchesIn(n) {
					call, ok := site.Call.(*ir.CallExpr)
					if !ok {
						return false
					}
					for _, arg := range call.Args {
						if arg.Type() == nil || !arg.Type().IsChan() || arg == cycle.done {
							continue
						}
						end := joins[site]
						if end.cycle != outer || end.phase != cycle || end.at != at || !queues.Has(workerChannel(arg)) {
							return false
						}
					}
				}
			}
		}
	}
	return true
}

// Match a single argument to the exact parameter of a direct launch.
func launchParam(spawn *ir.GoDeferStmt, source *ir.Name) *ir.Name {
	if spawn.Op() != ir.OGO || len(spawn.Init()) != 0 {
		return nil
	}
	fn := directTarget(spawn.Call)
	if fn == nil {
		return nil
	}
	call := spawn.Call.(*ir.CallExpr)
	if len(call.Init()) != 0 || len(call.Args) != fn.Type().NumParams() {
		return nil
	}
	var param *ir.Name
	for i, arg := range call.Args {
		if arg != source {
			continue
		}
		x, _ := fn.Type().Param(i).Nname.(*ir.Name)
		if param != nil || x == nil || x.Curfn != fn || x.Class != ir.PPARAM || x.Addrtaken() || !types.Identical(x.Type(), source.Type()) {
			return nil
		}
		param = x
	}
	return param
}

// A private completion must reach exactly one parameter of this
// launch. Producers never mention it in their body. The compiler adds
// the signal on exit. A waiter consumes it in exactly one receive
// statement. Count hidden operands as well as ordinary uses.
func completionParam(spawn *ir.GoDeferStmt, done *ir.Name, want int) *ir.Name {
	param := launchParam(spawn, done)
	if param == nil {
		return nil
	}
	fn := param.Curfn
	refs := 0
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if n == param {
			refs++
		}
		return refs > want || ir.DoChildrenWithHidden(n, visit)
	}
	ir.DoChildrenWithHidden(fn, visit)
	if refs != want {
		return nil
	}
	return param
}

// Reconstruct the signal after lifting. A regular task signals after
// its final defer. A result task instead transfers the final assignment
// through the private queue. Check that the only use of its parameter
// is the unconditional last send, with no earlier exit or deferred work.
func (tasks *taskChecks) validSignal(spawn *ir.GoDeferStmt, done *ir.Name) bool {
	if tasks.results[done] != nil {
		signal := completionParam(spawn, done, 1)
		if signal == nil || tasks.trees[spawn] != 0 {
			return false
		}
		fn := signal.Curfn
		if len(fn.Body) == 0 || tasks.completion[fn] != nil {
			return false
		}
		send, ok := fn.Body[len(fn.Body)-1].(*ir.SendStmt)
		return ok && send.Chan == signal && send.Value != nil && len(send.Init()) == 0 &&
			!ir.Any(fn, invalidResultControl)
	}
	var signal *ir.Name
	if tasks.trees[spawn] == 0 {
		signal = completionParam(spawn, done, 0)
	} else {
		// verifyTrees accounts for forwarding uses in the lifted body.
		signal = launchParam(spawn, done)
	}
	return signal != nil && tasks.completion[signal.Curfn] == signal
}

// Check the binding independently of the range count used when the
// completion channel was constructed.
func (p *joinPhase) add(tasks *taskChecks, done *ir.Name, spawn *ir.GoDeferStmt, loop *ir.RangeStmt, bounds *checker) bool {
	if !p.declared || p.wait != nil || !tasks.validSignal(spawn, done) {
		return false
	}
	size := tasks.trees[spawn]
	if size == 0 {
		size = 1
	}
	var repeat *ir.Name
	n := int64(1)
	if loop != nil {
		if loop.X == nil || loop.Label != nil {
			return false
		}
		n = workerIterations(loop)
		if n < 0 {
			repeat, n = bounds.taskLimit(workerTrips(loop))
			if repeat == nil {
				return false
			}
		}
	}
	if !p.count.add(repeat, n, size) {
		return false
	}
	p.sites = append(p.sites, spawn)
	return true
}

func (p *joinPhase) complete(tasks *taskChecks, done *ir.Name) bool {
	if p.invalid || p.wait == nil || p.wait.Label != nil || p.count.limit < 1 {
		return false
	}
	d := taskCycle{done: done, wait: p.wait, count: p.count.limit}
	if p.receiver == nil || !d.validReceiver(tasks, p.receiver) {
		return false
	}
	if !p.count.matches(p.wait.X, p.end.waiter) {
		return false
	}
	// validReceiver checked the entire drain, including any indexed
	// store. The exchange is lowered from the assignment, not its RHS.
	p.end.result, _ = p.wait.Body[0].(*ir.AssignStmt)
	return true
}
