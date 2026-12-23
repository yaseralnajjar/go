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
	tree bool // includes the effects of all descendant workers
	at   int
	// A drain split over several statements also needs every earlier
	// receive to establish the last event as a lifetime boundary.
	earlier []int
	waiter  *ir.GoDeferStmt // nil for a synchronous wait in main
}

type channelJoins map[*ir.GoDeferStmt]joinPoint

func (joins channelJoins) end(site *ir.GoDeferStmt, launch, exit int) joinPoint {
	if wait, ok := joins[site]; ok && wait.at > launch {
		return wait
	}
	return joinPoint{at: exit}
}

func (j joinPoint) before(at int, stmt ir.Node) bool {
	if j.waiter != nil {
		return j.at == at && stmt == j.waiter
	}
	return j.at < at
}

type joinPhase struct {
	count    int64 // exact number of launches, or upper bound for repeat
	repeat   *ir.Name
	variable *ir.RangeStmt
	signals  int64 // completion signals per iteration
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
// Batches, nested cycles and result messages have different protocols
// and cannot establish a close right here.
func (tasks *taskChecks) channelJoins(main *ir.Func) channelJoins {
	if len(tasks.waits) == 0 {
		return nil
	}
	phases := make(map[*ir.Name]*joinPhase)
	for _, done := range tasks.waits {
		if done == nil {
			return nil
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
			if !ok || p.wait != nil || p.count == 0 {
				p.invalid = true
				continue
			}
			p.wait, p.receiver, p.end = w, done, joinPoint{at: i}
			continue
		}
		loop, ranged := n.(*ir.RangeStmt)
		if cycle, ok := tasks.cycles[loop]; ok {
			// A cycle is one top-level statement. Its drain proves
			// retirement before the backedge, but cannot shorten a
			// channel lifetime within that same statement.
			site, roots := workerLaunch(cycle.launch)
			if site == nil || tasks.batches[roots] != nil {
				continue
			}
			p := phases[cycle.done]
			if p == nil {
				continue
			}
			limits := bounds.cycleBounds(cycle.before)
			if !cycle.valid(loop, tasks, limits) {
				p.invalid = true
				continue
			}
			for launch, inner := range tasks.launchesIn(cycle.launch) {
				if !p.add(tasks, cycle.done, launch, inner, limits) {
					p.invalid = true
					break
				}
			}
			p.wait, p.receiver, p.end = cycle.wait, cycle.done, joinPoint{at: i}
			continue
		}
		for spawn, loop := range tasks.launchesIn(n) {
			if waits := tasks.waiters[spawn]; len(waits) != 0 {
				if ranged || tasks.launches[spawn] != nil {
					return nil
				}
				// Match the entire prefix. A statement before any drain
				// could use a channel while its producers are still active.
				for k, w := range waits {
					done := tasks.waits[w]
					p := phases[done]
					if p == nil || p.wait != nil || p.count == 0 {
						return nil
					}
					x := completionParam(spawn, done, 1)
					if x == nil || k >= len(x.Curfn.Body) || x.Curfn.Body[k] != w {
						return nil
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
	return joins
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

// A worker signals its private parameter after its final defer. Check
// the argument at that exact parameter, independently of the range
// count that was used when the completion channel was constructed.
func (p *joinPhase) add(tasks *taskChecks, done *ir.Name, spawn *ir.GoDeferStmt, loop *ir.RangeStmt, bounds *checker) bool {
	if !p.declared || p.wait != nil || p.repeat != nil && loop != p.variable {
		return false
	}
	var signal *ir.Name
	size := tasks.trees[spawn]
	if size == 0 {
		signal = completionParam(spawn, done, 0)
		size = 1
	} else {
		// verifyTrees accounts for forwarding uses in the lifted body.
		signal = launchParam(spawn, done)
	}
	if signal == nil || tasks.completion[signal.Curfn] != signal {
		return false
	}
	n := int64(1)
	if loop != nil {
		if loop.X == nil || loop.Label != nil {
			return false
		}
		n = workerIterations(loop)
		if n < 0 {
			repeat, high := bounds.taskLimit(workerTrips(loop))
			if repeat == nil || p.count != 0 && (p.variable != loop || repeat != p.repeat) {
				return false
			}
			p.repeat, p.variable, n = repeat, loop, high
		}
	}
	if n < 1 || size < 1 || n > (maxTasks-p.count)/size {
		return false
	}
	p.count += n * size
	p.signals += size
	p.sites = append(p.sites, spawn)
	return true
}

func (p *joinPhase) complete(tasks *taskChecks, done *ir.Name) bool {
	if p.invalid || p.wait == nil || p.wait.Label != nil || p.count < 1 {
		return false
	}
	d := taskCycle{done: done, wait: p.wait, count: p.count}
	if p.receiver == nil || !d.validReceiver(tasks, p.receiver) {
		return false
	}
	if p.repeat != nil {
		roots := p.repeat
		if p.end.waiter != nil {
			roots = launchParam(p.end.waiter, roots)
		}
		return validCompletionTrips(p.wait.X, roots, p.signals)
	}
	return bound(p.wait.X, -1) == p.count
}
