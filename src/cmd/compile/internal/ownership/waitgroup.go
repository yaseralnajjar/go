// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"internal/abi/ownershipabi"
	"maps"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// One slot per launch lets each worker finish even before main starts
// waiting. The channel is private to the compiler, so a completion cannot
// be forged, observed by another receiver or lost to a close.
type taskGroup struct {
	batch *ir.RangeStmt
	taskCount
	decl        *ir.AssignStmt
	inits       ir.Nodes
	done        *ir.Name
	output      *taskResult
	reserved    *ir.Name // immutable argument of a dynamic Add
	completions completionCount
}

type taskChecks struct {
	signals       contextSignals              // private waits on captured cancellation signals
	versionWrites map[*ir.Name]bool           // shared snapshots selected during atomic lowering
	virtual       ir.NameSet                  // conditional borrows that must be eliminated
	inputs        map[*ir.RangeStmt]int       // number of bindings preceding a run of launches
	borrowWaits   map[*ir.GoDeferStmt]ir.Node // drains required for a shared replacement
	trees         map[*ir.GoDeferStmt]int64   // completion signals per root
	registrations map[*ir.Func][]registration
	joinRoot      map[*ir.Func]*ir.Func // runtime-joined trees only
	loads         map[ir.Node]*ir.Func  // scalar projections created for this task
	batches       map[*ir.RangeStmt]*taskBatch
	cycles        map[*ir.RangeStmt]taskSchedule
	launches      map[*ir.GoDeferStmt]*ir.Name        // private completion channel
	waits         map[ir.Node]*ir.Name                // matching complete drain
	waiters       map[*ir.GoDeferStmt][]*ir.RangeStmt // drains in a separate goroutine
	completion    map[*ir.Func]*ir.Name
	results       map[*ir.Name]*taskResult // destinations of a private completion channel
	stores        []*ir.AssignStmt
	snapshots     map[*ir.Name]bool
	returned      ir.NameSet // roots and captures with a private round trip
}

func (c *taskChecks) lowerWaitGroups(pkg *ir.Package) {
	if base.Ctxt.Pkgpath == "main" {
		for _, fn := range pkg.Funcs {
			if fn.Sym().Name == "main" && concreteBody(fn) {
				before := base.Errors()
				ir.WithFunc(fn, func() { c.lowerTasks(pkg, fn) })
				if base.Errors() != before {
					return
				}
				break
			}
		}
	}
	// No unaccounted read of a group (including copies, pointer aliases,
	// method values and extra Done calls) may survive the transformation.
	for _, fn := range pkg.Funcs {
		// A second writer may take the same value after a complete
		// join. Every capture of the root must have its own proof.
		for _, v := range fn.ClosureVars {
			if c.returned.Has(v.Canonical()) && !c.returned.Has(v) {
				reject(v, "a mutable task result cannot overlap another capture")
				return
			}
		}
		var visit func(ir.Node) bool
		visit = func(n ir.Node) bool {
			if x, ok := n.(*ir.Name); ok && x.Op() == ir.ONAME && waitGroupType(x.Type()) {
				reject(x, "WaitGroup requires a local group with a matching launch and wait")
				return true
			}
			return ir.DoChildrenWithHidden(n, visit)
		}
		if ir.DoChildrenWithHidden(fn, visit) {
			return
		}
	}
}

// Each explicit launch consumes one prior Add. Go and Add immediately
// followed by a launch contribute the same number of starts and finishes.
// Keeping reservations separate prevents a Go from hiding an extra Done.
type taskCount struct {
	pending, launched int64
}

func (c *taskCount) reserve(n int64) bool {
	if n <= 0 || n > maxTasks-c.launched-c.pending {
		return false
	}
	c.pending += n
	return true
}

func (c *taskCount) launch(n int64, registered bool) bool {
	if !registered && !c.reserve(n) {
		return false
	}
	if n <= 0 || n > c.pending {
		return false
	}
	c.pending -= n
	c.launched += n
	return true
}

func (c *taskCount) finish() (int64, bool) {
	if c.pending != 0 {
		return 0, false
	}
	n := c.launched
	c.launched = 0
	return n, true
}

type taskGroups map[*ir.Name]*taskGroup

func groupDecl(fn *ir.Func, n ir.Node) *ir.Name {
	return syncDecl(fn, n, waitGroupType)
}

// Replace each declaration in source order. Each completed phase has
// its own channel. An empty Wait needs no storage or synchronization.
func (groups taskGroups) finish(fn *ir.Func) {
	if len(groups) == 0 {
		return
	}
	var body ir.Nodes
	for _, stmt := range fn.Body {
		if as, ok := stmt.(*ir.AssignStmt); ok {
			if x, ok := as.X.(*ir.Name); ok {
				if g := groups[x]; g != nil && as == g.decl {
					if g.launched != 0 || g.pending != 0 {
						reject(as, "WaitGroup requires a matching Wait")
					}
					body = append(body, g.inits...)
					continue
				}
			}
		}
		body = append(body, stmt)
	}
	fn.Body = body
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return groups[x] != nil })
}

func makeWorkerChannel(ch *ir.Name, capacity int64) ir.Node {
	start := ch.Pos()
	mk := ir.NewMakeExpr(start, ir.OMAKECHAN, ir.NewInt(start, capacity), nil)
	mk.SetType(ch.Type())
	mk.SetTypecheck(1)
	as := ir.NewAssignStmt(start, ch, mk)
	as.Def, ch.Defn = true, as
	as.SetInit(ir.Nodes{ir.NewDecl(start, ir.ODCL, ch)})
	return typecheck.Stmt(as)
}

func (g *taskGroup) wait(call ir.Node, checks *taskChecks) ir.Node {
	pos := call.Pos()
	count, ok := g.finish()
	if !ok || count != g.completions.limit {
		reject(call, "WaitGroup requires one completion for each task")
		return call
	}
	if count == 0 {
		return typecheck.Stmt(ir.NewBlockStmt(pos, nil))
	}
	capacity := count
	if g.batch != nil {
		capacity = ownershipabi.InlineWorkers
	}
	g.inits = append(g.inits, makeWorkerChannel(g.done, capacity))
	n := g.completions.expr(pos)
	g.completions = completionCount{}
	var wait ir.Node
	if g.output != nil {
		if checks.results == nil {
			checks.results = make(map[*ir.Name]*taskResult)
		}
		checks.results[g.done] = g.output
	}
	if g.batch != nil {
		wait = g.batchWait(call, checks, count, n)
	} else {
		body := g.receive(pos, checks, count)
		wait = typecheck.Stmt(ir.NewRangeStmt(pos, nil, nil, n, body, false))
	}
	if checks.waits == nil {
		checks.waits = make(map[ir.Node]*ir.Name)
	}
	checks.waits[wait] = g.done
	g.done, g.output = nil, nil
	return wait
}

// Identify the phase for diagnostics before repeated discards a loop
// whose trip count could not be proved. Leave unrelated loops alone.
func (groups taskGroups) launchLoop(loop *ir.RangeStmt, fn *ir.Func) bool {
	if len(loop.Body) != 1 && len(loop.Body) != 2 {
		return false
	}
	last := loop.Body[len(loop.Body)-1]
	if x, op := waitCall(last); op == ".Go" {
		return groups[x] != nil
	}
	_, v := doneTask(last, fn)
	return v != nil && groups[v.Outer] != nil
}

// A range may contain an uninterrupted sequence of Go calls. Each
// registers exactly once per iteration. An explicit Add(1) instead
// applies only to the single following launch. Return a slice of the
// original body so lowering preserves both evaluation and launch order.
func (groups taskGroups) repeated(r *ir.RangeStmt, count int64) (ir.Nodes, *taskGroup) {
	if count < 1 || count > maxTasks || len(r.Body) == 0 {
		return nil, nil
	}
	if len(r.Body) == 1 {
		return r.Body, nil
	}
	if x, op := waitCall(r.Body[0]); op == ".Add" && groups[x] != nil && len(r.Body) == 2 {
		delta := r.Body[0].(*ir.CallExpr).Args[1]
		if bound(delta, -1) == 1 && len(delta.Init()) == 0 {
			return r.Body[1:], groups[x]
		}
		return nil, nil
	}
	// Give cell normalization a chance to discharge address bindings.
	// Only private integer computations may survive (see checkLaunchInputs).
	start := 0
	for start < len(r.Body) && r.Body[start].Op() == ir.OAS {
		start++
	}
	for _, stmt := range r.Body[start:] {
		if x, op := waitCall(stmt); op != ".Go" || groups[x] == nil {
			return nil, nil
		}
	}
	return r.Body[start:], nil
}

// Reading the range operand again at Wait must be indistinguishable
// from saving it at launch. In particular, a second call to a size
// function or a read of a reassigned name is not a completion count.
func (c *checker) taskLimit(v ir.Node) (*ir.Name, int64) {
	x, ok := v.(*ir.Name)
	if !ok || x.Curfn != c.fn || !x.Type().IsInteger() || !stableWorkerLocal(x) {
		return nil, -1
	}
	return x, c.workerLimit(x)
}

// A variable Add must reserve exactly the tickets consumed by the
// next registered range. Check nonnegativity here, even when the
// range would execute zero iterations. Check identity at start, where
// we know the actual consumer even with intervening parent work.
func (g *taskGroup) add(delta ir.Node, bounds *checker) bool {
	if len(delta.Init()) != 0 || g.reserved != nil {
		return false
	}
	if k := bound(delta, -1); k >= 0 {
		return g.reserve(k)
	}
	if g.pending != 0 {
		return false
	}
	// Add takes an int even when the range has a narrower or
	// unsigned index. Compare the source binding, not a converted
	// copy. The checks below prove 0 <= delta <= maxTasks, so this
	// final conversion to int preserves every possible count.
	if conv, ok := delta.(*ir.ConvExpr); ok && (conv.Op() == ir.OCONV || conv.Op() == ir.OCONVNOP) &&
		conv.Type() == types.Types[types.TINT] && conv.X.Type().IsInteger() && len(conv.X.Init()) == 0 {
		delta = conv.X
	}
	x, k := bounds.taskLimit(delta)
	if x == nil {
		return false
	}
	if lo, _ := bounds.integerBounds(delta); lo < 0 && delta.Type().IsSigned() {
		v := ir.StaticValue(delta)
		if !types.Identical(v.Type(), delta.Type()) || bound(v, -1) < 0 {
			return false
		}
	}
	if !g.reserve(k) {
		return false
	}
	g.reserved = x
	return true
}

// An explicit registration belongs to the exact range that consumes
// it. Equal upper bounds do not imply equal runtime counts.
func (g *taskGroup) start(n int64, registered bool, repeat *ir.Name) bool {
	if repeat == nil {
		if g.reserved != nil {
			return false
		}
	} else if registered {
		if g.reserved != repeat || g.pending != n {
			return false
		}
	} else if g.reserved != nil || g.pending != 0 {
		return false
	}
	if !g.launch(n, registered) {
		return false
	}
	g.reserved = nil
	return g.completions.add(repeat, n, 1)
}

// taskLowering tracks the group state across top-level statements
// and the contiguous launches of a repeated phase.
type taskLowering struct {
	*taskChecks
	pkg    *ir.Package
	fn     *ir.Func
	groups taskGroups
	active int
	direct bool
}

func (c *taskChecks) lowerTasks(pkg *ir.Package, fn *ir.Func) {
	liftCycleGroups(fn)
	groups := make(taskGroups)
	delegated := make(taskGroups)
	bounds := checker{fn: fn}
	// Track which completions are still outstanding when choosing a
	// batch. A direct launch has no Wait and pins its slots for the
	// rest of main. The handoff pass checks this independently after
	// all launches and waits have been lowered.
	l := taskLowering{taskChecks: c, pkg: pkg, fn: fn, groups: groups}
	for i, n := range fn.Body {
		if i > 0 && !l.direct {
			prev := fn.Body[i-1]
			if loop, ok := prev.(*ir.RangeStmt); ok && len(loop.Body) == 1 {
				prev = loop.Body[0]
			}
			if spawn, ok := prev.(*ir.GoDeferStmt); ok && spawn.Op() == ir.OGO && c.launches[spawn] == nil {
				l.direct = true
			}
		}
		bounds.launchGuard(n)
		if x := groupDecl(fn, n); x != nil {
			groups[x] = &taskGroup{decl: n.(*ir.AssignStmt)}
			continue
		}
		if len(groups) == 0 {
			continue
		}
		if c.delegateWaits(fn, n, groups, delegated) {
			continue
		}
		if r, ok := n.(*ir.RangeStmt); ok && cycleRange(r) {
			if spans := cycleJoins(r.Body); len(spans) != 0 {
				l.lowerSchedule(i, r, spans, &bounds)
				if base.Errors() != 0 {
					return
				}
				continue
			}
		}
		x, op := waitCall(n)
		if g := groups[x]; g != nil {
			switch op {
			case ".Wait":
				if g.done != nil {
					l.active--
				}
				fn.Body[i] = g.wait(n, c)
				continue
			case ".Add":
				delta := n.(*ir.CallExpr).Args[1]
				if !g.add(delta, &bounds) {
					reject(n, "WaitGroup.Add requires a positive bounded task count")
					return
				}
				fn.Body[i] = typecheck.Stmt(ir.NewBlockStmt(n.Pos(), nil))
				continue
			}
		}
		l.lowerLaunch(i, fn.Body[i:i+1], &bounds, nil, nil, true)
		if base.Errors() != 0 {
			return
		}
	}
	maps.Copy(groups, delegated)
	groups.finish(fn)
}

// Keep every parent statement and its guards on the correct side of
// each join. In particular a later guard cannot bound earlier launches.
func (l *taskLowering) lowerSchedule(i int, outer *ir.RangeStmt, spans []cycleSpan, bounds *checker) {
	schedule := make(taskSchedule, len(spans))
	var parent ir.Nodes
	start := 0
	for k, span := range spans {
		before := outer.Body[start:span.first]
		parent = append(parent, before...)
		schedule[k].before = before
		start = span.wait + 1
	}
	tail := outer.Body[start:]
	parent = append(parent, tail...)
	schedule[len(schedule)-1].after = tail
	for k, span := range spans {
		phase := l.groups[span.group]
		if phase == nil || phase.pending != 0 || phase.launched != 0 {
			reject(outer, "repeated WaitGroup requires a fresh phase")
			return
		}
		p := &schedule[k]
		bounds = bounds.cycleBounds(p.before)
		p.active = l.lowerCycle(i, outer, phase, span, bounds, parent)
		if base.Errors() != 0 {
			return
		}
		p.done, p.count = phase.done, phase.launched
		p.wait, _ = phase.wait(outer.Body[span.wait], l.taskChecks).(*ir.RangeStmt)
		if p.wait == nil {
			return
		}
	}
	schedule.install(outer)
	if l.cycles == nil {
		l.cycles = make(map[*ir.RangeStmt]taskSchedule)
	}
	l.cycles[outer] = schedule
}

func (l *taskLowering) lowerCycle(i int, outer *ir.RangeStmt, phase *taskGroup, span cycleSpan, limits *checker, parent ir.Nodes) ir.Nodes {
	var active ir.Nodes
	for j := span.first; j < span.wait; j++ {
		n := outer.Body[j]
		if x, op := waitCall(n); op == ".Add" {
			if l.groups[x] != phase || !phase.add(n.(*ir.CallExpr).Args[1], limits) {
				reject(n, "repeated WaitGroup requires a bounded registration count")
				return nil
			}
			continue
		}
		if !cycleRegistration(n, span.group) {
			// Keep a stable boundary even when record and storage
			// analysis expand one parent statement into several.
			first := j
			for j+1 < span.wait && !cycleRegistration(outer.Body[j+1], span.group) {
				j++
			}
			body := slices.Clone(outer.Body[first : j+1])
			active.Append(typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body)))
			continue
		}
		previous := phase.launched
		single := len(active) == 0 && j+1 == span.wait
		l.lowerLaunch(i, outer.Body[j:j+1], limits, phase, parent, single)
		if base.Errors() != 0 {
			return nil
		}
		if previous == phase.launched {
			reject(n, "repeated WaitGroup requires a matching launch and Wait")
			return nil
		}
		active.Append(outer.Body[j])
	}
	return active
}

// All sites in a range execute in source order with the same index.
// A result channel or a batch drain is exclusive to a single launch.
func (l *taskLowering) lowerLaunch(i int, slots ir.Nodes, limits *checker, phase *taskGroup, parent ir.Nodes, single bool) {
	n := slots[0]
	c, fn, pkg, groups := l.taskChecks, l.fn, l.pkg, l.groups
	count := int64(1)
	var paired *taskGroup
	var repeat *ir.Name
	loop, repeated := n.(*ir.RangeStmt)
	if repeated {
		count = workerIterations(loop)
		if count < 0 {
			repeat, count = limits.taskLimit(workerTrips(loop))
		}
		if count < 0 && groups.launchLoop(loop, fn) {
			if loop.X.Type().IsSlice() {
				reject(loop.X, "WaitGroup slice range requires a fixed length or a stable prefix with a bounded immutable count")
			} else {
				reject(loop.X, "WaitGroup range requires an immutable integer count with a proven upper bound")
			}
			return
		}
		slots, paired = groups.repeated(loop, count)
		if paired == nil && len(slots) > 0 && len(slots) < len(loop.Body) {
			if c.inputs == nil {
				c.inputs = make(map[*ir.RangeStmt]int)
			}
			c.inputs[loop] = len(loop.Body) - len(slots)
			single = false
		}
	}
	for j := range slots {
		slot := &slots[j]
		x, op := waitCall(*slot)
		g := groups[x]
		var task *ir.Func
		if op == ".Go" && g != nil && paired == nil {
			task = groupTask(pkg, fn, (*slot).(*ir.CallExpr))
			if task == nil {
				continue
			}
			pos := (*slot).Pos()
			call := typecheck.Call(pos, task.OClosure, nil, false)
			spawn := ir.NewGoDeferStmt(pos, ir.OGO, call)
			spawn.SetTypecheck(1)
			*slot = spawn
		} else {
			task, x = doneTask(*slot, fn)
			if task == nil {
				continue
			}
			g = groups[x.Outer]
			if g == nil || paired != nil && g != paired {
				continue
			}
			if paired != nil {
				loop.Body = loop.Body[1:]
			}
			if task.Body[0].Op() == ir.ODEFER {
				task.Body = task.Body[1:]
			} else {
				task.Body = task.Body[:len(task.Body)-1]
			}
			task.ClosureVars = slices.DeleteFunc(task.ClosureVars, func(v *ir.Name) bool { return v == x })
		}
		if phase != nil && g != phase {
			reject(n, "repeated WaitGroup requires a matching launch and Wait")
			return
		}
		// A batch drain or a result channel would join just one site.
		joined := single && len(slots) == 1 && (phase != nil || g.immediateWait(fn, i))
		registered := op != ".Go" && paired == nil
		// Batching is an optimization for an isolated, finite group.
		// A task that needs another channel may depend on a later
		// launch. Give such tasks separate worker slots and defer the
		// entire drain to Wait, even when the range exceeds one batch.
		if !l.direct && l.active == 0 && count > ownershipabi.InlineWorkers && joined && loop != nil && g.launched == 0 &&
			(registered && g.pending == count || !registered && g.pending == 0) &&
			independentTask(task) {
			g.batch = loop
		}
		if !g.start(count, registered, repeat) {
			if repeat != nil || g.reserved != nil {
				reject(n, "variable WaitGroup range requires matching registrations and a bounded total count")
				return
			}
			reject(n, "WaitGroup requires a bounded launch and a preceding Add for each Done")
			return
		}
		if g.done == nil {
			if phase == nil {
				l.active++
			}
			g.done = fn.NewLocal(g.decl.Pos(), typecheck.LookupNum(".completion", len(fn.Dcl)), types.NewChan(types.Types[types.TINT], types.Cboth))
		}
		if c.launches == nil {
			c.launches = make(map[*ir.GoDeferStmt]*ir.Name)
		}
		c.launches[(*slot).(*ir.GoDeferStmt)] = g.done
		if joined {
			c.capture(pkg, task)
		}
		ir.WithFunc(task, func() {
			if joined && g.deliver(task, c, i, loop, count, parent) {
				return
			}
			if c.completion == nil {
				c.completion = make(map[*ir.Func]*ir.Name)
			}
			c.completion[task] = ir.NewClosureVar(task.Pos(), task, g.done)
			if op == ".Go" {
				size := c.expandTree(pkg, task, x)
				if size == 0 || size > maxTasks/count || size > 1 && g.batch != nil {
					reject(n, "nested WaitGroup requires bounded registrations on the same group")
					return
				}
				if size > 1 {
					if c.joinRoot[task] != nil {
						size = 1
					} else if !g.launch((size-1)*count, false) || !g.completions.add(repeat, count, size-1) {
						reject(n, "too many nested WaitGroup registrations")
						return
					}
					if c.trees == nil {
						c.trees = make(map[*ir.GoDeferStmt]int64)
					}
					c.trees[(*slot).(*ir.GoDeferStmt)] = size
				}
			}
		})
	}
}

func groupTask(pkg *ir.Package, fn *ir.Func, call *ir.CallExpr) *ir.Func {
	arg := call.Args[1]
	if len(arg.Init()) != 0 {
		return nil
	}
	switch a := arg.(type) {
	case *ir.ClosureExpr:
		if a.Func.ClosureParent == fn && a.Func.OClosure == a {
			return a.Func
		}
	case *ir.Name:
		if a.Class == ir.PFUNC && a.Func != nil && a.Func.Type().Recv() == nil && !a.Func.Type().HasShape() {
			return groupCall(pkg, fn, a)
		}
	}
	return nil
}

// Wrap a known target in a worker so both named functions and proved
// closure bindings pass through the ordinary launch and join checks.
func groupCall(pkg *ir.Package, fn *ir.Func, x *ir.Name) *ir.Func {
	pos := x.Pos()
	task := ir.NewClosureFunc(pos, pos, ir.OGO, types.NewSignature(nil, nil, nil), fn, pkg, 0)
	task.DeclareParams(true)
	task.Endlineno = pos
	ir.WithFunc(task, func() {
		if x.Class != ir.PFUNC && x.Class != ir.PEXTERN {
			x = captureLocal(task, x.Canonical())
		}
		task.Body = ir.Nodes{typecheck.Call(pos, x, nil, false)}
	})
	return task
}

func taskLiteral(n ir.Node, fn *ir.Func) *ir.Func {
	s, ok := n.(*ir.GoDeferStmt)
	if !ok || s.Op() != ir.OGO || len(s.Init()) != 0 {
		return nil
	}
	call, ok := s.Call.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.IsDDD {
		return nil
	}
	lit, ok := call.Fun.(*ir.ClosureExpr)
	if !ok || len(lit.Init()) != 0 || lit.Func.ClosureParent != fn || lit.Func.OClosure != lit || len(lit.Func.Body) == 0 {
		return nil
	}
	return lit.Func
}

// Either register Done on entry or prove it is the last operation.
// Moving a trailing Done across a defer or an early exit would change
// which effects happen before Wait returns.
func doneTask(n ir.Node, fn *ir.Func) (*ir.Func, *ir.Name) {
	task := taskLiteral(n, fn)
	if task == nil {
		return nil, nil
	}
	last := task.Body[len(task.Body)-1]
	if d, ok := task.Body[0].(*ir.GoDeferStmt); ok && d.Op() == ir.ODEFER {
		if d.DeferAt != nil || len(d.Init()) != 0 {
			return nil, nil
		}
		last = d.Call
	} else if ir.Any(task, invalidResultControl) {
		return nil, nil
	}
	v, op := waitCall(last)
	if op != ".Done" || !v.IsClosureVar() || v.Outer == nil || v.Canonical() != v.Outer {
		return nil, nil
	}
	return task, v
}

func waiterGroup(n ir.Node) *ir.Name {
	v, op := waitCall(n)
	if op != ".Wait" || !v.IsClosureVar() || v.Outer == nil || v.Canonical() != v.Outer {
		return nil
	}
	return v
}

// A leading sequence of waits orders the rest of this worker after
// each producer group. None of the waits synchronize main, so keep
// the captures and worker slots live and prohibit group reuse.
func (c *taskChecks) delegateWaits(fn *ir.Func, n ir.Node, groups, delegated taskGroups) bool {
	task := taskLiteral(n, fn)
	if task == nil {
		return false
	}
	var waits []*ir.RangeStmt
	for i, stmt := range task.Body {
		v := waiterGroup(stmt)
		if v == nil {
			break
		}
		g := groups[v.Outer]
		if g == nil || g.done == nil || g.pending != 0 || g.batch != nil || g.output != nil {
			break
		}
		wait := g.workerWait(c, task, stmt, v)
		if wait == nil {
			break
		}
		task.Body[i] = wait
		waits = append(waits, wait)
		delegated[v.Outer] = g
		delete(groups, v.Outer)
	}
	if len(waits) == 0 {
		return false
	}
	if c.waiters == nil {
		c.waiters = make(map[*ir.GoDeferStmt][]*ir.RangeStmt)
	}
	c.waiters[n.(*ir.GoDeferStmt)] = waits
	return true
}

// Pass the private completion channel by value. Never pass a pointer
// to the WaitGroup in the launching frame.
func (g *taskGroup) workerWait(c *taskChecks, task *ir.Func, stmt ir.Node, v *ir.Name) *ir.RangeStmt {
	done := g.done
	wait, ok := g.wait(stmt, c).(*ir.RangeStmt)
	if !ok {
		return nil
	}
	task.ClosureVars = slices.DeleteFunc(task.ClosureVars, func(y *ir.Name) bool { return y == v })
	recv := wait.Body[0].(*ir.UnaryExpr)
	recv.X = ir.NewClosureVar(recv.Pos(), task, done)
	// Each immutable trip count crosses the same closure boundary as
	// the channel. Reuse any capture already needed by the waiter.
	var capture func(ir.Node) ir.Node
	capture = func(n ir.Node) ir.Node {
		if x, ok := n.(*ir.Name); ok {
			return captureLocal(task, x)
		}
		ir.EditChildren(n, capture)
		return n
	}
	wait.X = capture(wait.X)
	return wait
}

func (g *taskGroup) immediateWait(fn *ir.Func, i int) bool {
	if i+1 >= len(fn.Body) {
		return false
	}
	group, op := waitCall(fn.Body[i+1])
	return op == ".Wait" && group == g.decl.X
}

func capturesLocal(fn *ir.Func, x *ir.Name) bool {
	return slices.ContainsFunc(fn.ClosureVars, func(v *ir.Name) bool { return v.Canonical() == x })
}

// When main waits immediately, a captured scalar or field need only be
// immutable for the duration of the task. The lifting pass still checks
// address taking, capture identity and the range's iteration semantics.
func (c *taskChecks) capture(pkg *ir.Package, task *ir.Func) {
	for _, v := range task.ClosureVars {
		x := v.Outer
		if x == nil || x.Addrtaken() || v.Addrtaken() || !scalar(v.Type()) && !taskOwner(task, x) || writesIndices(task.Body, v, nil) {
			continue
		}
		if slices.ContainsFunc(pkg.Funcs, func(fn *ir.Func) bool { return fn != task && capturesLocal(fn, x) }) {
			continue
		}
		if c.snapshots == nil {
			c.snapshots = make(map[*ir.Name]bool)
		}
		c.snapshots[v] = true
	}
}
