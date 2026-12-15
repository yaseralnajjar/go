// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Each nonempty WaitGroup phase has a distinct private completion
// channel. Only a top-level, complete drain ends the worker's access.
// An unjoined worker keeps access until main exits.
type channelJoins map[*ir.GoDeferStmt]int

func (joins channelJoins) end(site *ir.GoDeferStmt, launch, exit int) int {
	if wait, ok := joins[site]; ok && wait > launch {
		return wait
	}
	return exit
}

type joinPhase struct {
	count    int64 // exact number of launches, or upper bound for repeat
	repeat   *ir.Name
	sites    []*ir.GoDeferStmt
	declared bool
	refs     int
	wait     *ir.RangeStmt
	end      int
	invalid  bool
}

// Verify the lowered program before using Wait to shorten a channel
// lifetime. The private name may occur only in its declaration and
// definition, once per launch site, and once in the final receive.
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
	var countRefs func(ir.Node) bool
	countRefs = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok {
			if p := phases[x]; p != nil {
				p.refs++
			}
		}
		return ir.DoChildrenWithHidden(n, countRefs)
	}
	ir.DoChildrenWithHidden(main, countRefs)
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
			p.wait, p.end = w, i
			continue
		}
		loop, ranged := n.(*ir.RangeStmt)
		if ranged {
			if len(loop.Body) != 1 {
				continue
			}
			n = loop.Body[0]
		}
		spawn, ok := n.(*ir.GoDeferStmt)
		if !ok {
			continue
		}
		done := tasks.launches[spawn]
		if p := phases[done]; p != nil && !p.add(tasks, done, spawn, loop, &bounds) {
			p.invalid = true
		}
	}
	joins := make(channelJoins)
	for done, p := range phases {
		if p.complete(tasks, done) {
			for _, site := range p.sites {
				joins[site] = p.end
			}
		}
	}
	return joins
}

// A worker signals its private parameter after its final defer. Check
// the argument at that exact parameter, independently of the range
// count that was used when the completion channel was constructed.
func (p *joinPhase) add(tasks *taskChecks, done *ir.Name, spawn *ir.GoDeferStmt, loop *ir.RangeStmt, bounds *checker) bool {
	if !p.declared || p.wait != nil || p.repeat != nil || spawn.Op() != ir.OGO || len(spawn.Init()) != 0 {
		return false
	}
	fn := directTarget(spawn.Call)
	signal := tasks.completion[fn]
	if fn == nil || signal == nil || ir.Any(fn, func(n ir.Node) bool { return n == signal }) {
		return false
	}
	call := spawn.Call.(*ir.CallExpr)
	if len(call.Init()) != 0 || len(call.Args) != fn.Type().NumParams() {
		return false
	}
	found := false
	for i, arg := range call.Args {
		if arg == done {
			if found || fn.Type().Param(i).Nname != signal {
				return false
			}
			found = true
		}
	}
	if !found {
		return false
	}
	n := int64(1)
	if loop != nil {
		if loop.X == nil || loop.Label != nil {
			return false
		}
		n = workerIterations(loop)
		if n < 0 {
			if p.count != 0 || loop.Value != nil {
				return false
			}
			p.repeat, n = bounds.taskLimit(loop.X)
		}
	}
	if n < 1 || n > maxTasks-p.count {
		return false
	}
	p.count += n
	p.sites = append(p.sites, spawn)
	return true
}

func (p *joinPhase) complete(tasks *taskChecks, done *ir.Name) bool {
	if p.invalid || p.wait == nil || p.wait.Label != nil || p.count < 1 || p.refs != len(p.sites)+3 {
		return false
	}
	d := taskCycle{done: done, wait: p.wait, count: p.count}
	if !d.validDrain(tasks) {
		return false
	}
	if p.repeat != nil {
		return p.wait.X == p.repeat
	}
	return bound(p.wait.X, -1) == p.count
}
