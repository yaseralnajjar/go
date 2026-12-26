// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"iter"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A schedule partitions one loop body in source order. Each phase owns
// the parent work since the preceding Wait, the active interval, and its drain.
// Only the last phase can have a trailing continuation. The same source
// group can be reused, but the completion handles are always distinct.
type taskSchedule []taskCycle

// A cycle reuses the same capture slots and private completion channel.
// The launch and its complete drain must be inseparable on every backedge.
type taskCycle struct {
	active        ir.Nodes // registrations and parent work up to the drain
	wait          *ir.RangeStmt
	done          *ir.Name
	count         int64
	shares        []*ir.OwnershipShare
	before, after ir.Nodes // parent work outside the publication interval
}

// Keep both range bindings when identifying a worker. The outer
// loop never multiplies the number of simultaneously live workers.
type workerStart struct {
	site        *ir.GoDeferStmt
	loop, outer *ir.RangeStmt
}

func (c *taskChecks) workerStarts(body ir.Nodes) iter.Seq2[int, workerStart] {
	return func(yield func(int, workerStart) bool) {
		for i, stmt := range body {
			outer, _ := stmt.(*ir.RangeStmt)
			schedule := c.cycles[outer]
			if schedule == nil {
				outer = nil
				schedule = taskSchedule{{active: body[i : i+1]}}
			}
			for _, phase := range schedule {
				for _, launch := range phase.active {
					for site, loop := range c.launchesIn(launch) {
						if !yield(i, workerStart{site, loop, outer}) {
							return
						}
					}
				}
			}
		}
	}
}

// The enclosing loop runs sequentially. Its trip count does not
// consume worker slots. Restrict it to ranges checked by the ordinary
// loop path, which also brackets the stack pool.
func cycleRange(r *ir.RangeStmt) bool {
	if r == nil || r.Label != nil || r.X == nil {
		return false
	}
	t := r.X.Type()
	return t.IsInteger() && r.Value == nil || t.IsString() || (t.IsArray() || t.IsSlice()) && scalar(t.Elem())
}

// A zero-value group local to a cycle cannot be observed across
// iterations. Move its declaration to the enclosing block so that the
// private completion buffer can be reused. The ordinary task checks
// still reject any alias or unmatched use of the original variable.
func liftCycleGroups(fn *ir.Func) {
	var body ir.Nodes
	start := 0
	for i, n := range fn.Body {
		r, ok := n.(*ir.RangeStmt)
		if !ok || !cycleRange(r) || len(r.Body) < 3 {
			continue
		}
		var local ir.NameSet
		for _, span := range cycleJoins(r.Body) {
			local.Add(span.group)
		}
		if len(local) == 0 {
			continue
		}
		r.Body = slices.DeleteFunc(r.Body, func(stmt ir.Node) bool {
			x := groupDecl(fn, stmt)
			if x == nil || !local.Has(x) {
				return false
			}
			body = append(body, fn.Body[start:i]...)
			body = append(body, stmt)
			start = i
			return true
		})
	}
	if body != nil {
		fn.Body = append(body, fn.Body[start:]...)
	}
}

// A generation starts at the first registration since the preceding
// Wait. Parent work inside this interval must fall through to the drain.
// Work on either side may exit without stranding a registration or loan.
type cycleSpan struct {
	group       *ir.Name
	first, wait int
}

func cycleJoins(body ir.Nodes) []cycleSpan {
	var spans []cycleSpan
	start := 0
	for i, n := range body {
		x, op := waitCall(n)
		if op != ".Wait" {
			continue
		}
		first := start
		for first < i && !cycleRegistration(body[first], x) {
			first++
		}
		if first == i {
			return nil
		}
		spans = append(spans, cycleSpan{x, first, i})
		start = i + 1
	}
	return spans
}

func cycleRegistration(n ir.Node, group *ir.Name) bool {
	if r, ok := n.(*ir.RangeStmt); ok {
		if len(r.Body) == 0 {
			return false
		}
		n = r.Body[0]
		if n.Op() == ir.OAS {
			n = r.Body[len(r.Body)-1]
		}
	}
	if n.Op() == ir.OGO {
		return true
	}
	x, op := waitCall(n)
	return x == group && (op == ".Go" || op == ".Add")
}

// Only integer limits on stable names contribute to launch counts.
// Guard facts from this iteration must not reach another loop or a
// later statement in main, even if no iteration actually ran.
func (c *checker) cycleBounds(before ir.Nodes) *checker {
	if len(before) == 0 {
		return c
	}
	local := &checker{fn: c.fn, intLimits: slices.Clip(c.intLimits)}
	for _, stmt := range before {
		local.launchGuard(stmt)
	}
	return local
}

// Every generation publishes the current parent values. No parent
// continuation or loop backedge can precede the matching acquisitions.
func (s taskSchedule) body() ir.Nodes {
	n := 0
	for _, p := range s {
		n += len(p.before) + 2*len(p.shares) + len(p.active) + 1 + len(p.after)
	}
	body := make(ir.Nodes, 0, n)
	for _, p := range s {
		body = append(body, p.before...)
		for _, share := range p.shares {
			body = append(body, share.Publish)
		}
		body = append(body, p.active...)
		body = append(body, p.wait)
		for _, share := range p.shares {
			body = append(body, share.Acquire)
		}
		body = append(body, p.after...)
	}
	return body
}

// Keep the parent spans in the actual loop. Normalizing a declaration
// can replace it with a block of scalar snapshots. Publication must
// retain those stores, and the verifier must inspect the new statements.
// Keep independent copies of all launches, transfers and drains so
// replacing a synchronization event still invalidates the schedule.
func (s taskSchedule) install(r *ir.RangeStmt) {
	r.Body = s.body()
	at := 0
	take := func(n int) ir.Nodes {
		start := at
		at += n
		return r.Body[start:at:at]
	}
	for i := range s {
		p := &s[i]
		p.before = take(len(p.before))
		at += 2*len(p.shares) + len(p.active) + 1
		p.after = take(len(p.after))
	}
}

// A phase can only use guards that dominate its first launch. Record
// the position alongside the proof so loans on the same cell in two
// different phases never share a publication or acquisition.
type phaseProof struct {
	*taskCycle
	first  int
	bounds *checker
}

// The same phase proof drives channel retirement, shared publication
// and worker placement. Preserve the failing operation across callers
// so a rejected access is never reported as a missing completion.
type phaseFailure struct {
	at     ir.Node
	reason string
}

func (f *phaseFailure) report() { reject(f.at, f.reason) }

// Check the actual loop and drain before assigning a reusable worker
// interval. A shorter drain could allow the next iteration to resume
// while a worker still has access to its argument snapshot.
func (s taskSchedule) prove(r *ir.RangeStmt, checks *taskChecks, bounds *checker) ([]phaseProof, *phaseFailure) {
	failure := phaseFailure{r, "repeated WaitGroup requires a complete join for each phase"}
	if len(s) == 0 || !cycleRange(r) || !slices.Equal(r.Body, s.body()) {
		return nil, &failure
	}
	var private ir.NameSet
	for i, p := range s {
		if p.done == nil || private.Has(p.done) || i+1 < len(s) && len(p.after) != 0 {
			return nil, &failure
		}
		private.Add(p.done)
	}
	// Parent work may exit between phases, but it may never touch
	// any completion, bypass a drain or start an unaccounted worker.
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && private.Has(x) {
			return true
		}
		return n.Op() == ir.OGO || n.Op() == ir.OCLOSURE || n.Op() == ir.OGOTO || ir.DoChildrenWithHidden(n, invalid)
	}
	proofs := make([]phaseProof, len(s))
	at := 0
	for i, p := range s {
		if slices.ContainsFunc(p.before, invalid) || slices.ContainsFunc(p.after, invalid) {
			return nil, &failure
		}
		bounds = bounds.cycleBounds(p.before)
		if !p.valid(checks, bounds, invalid, &failure) {
			return nil, &failure
		}
		at += len(p.before) + len(p.shares)
		proofs[i] = phaseProof{&s[i], at, bounds}
		at += len(p.active) + 1 + len(p.shares) + len(p.after)
	}
	return proofs, nil
}

// Planning visits phases in source order, including ordinary statements
// that may open or close a nonrepeated group. The body checker separately
// reestablishes each limit before indexing the capture array.
func (c *taskChecks) workerPhases(fn *ir.Func) iter.Seq2[int, phaseProof] {
	return func(yield func(int, phaseProof) bool) {
		bounds := checker{fn: fn}
		for i, stmt := range fn.Body {
			bounds.launchGuard(stmt)
			r, _ := stmt.(*ir.RangeStmt)
			schedule, ok := c.cycles[r]
			if !ok {
				if !yield(i, phaseProof{bounds: &bounds}) {
					return
				}
				continue
			}
			proofs, failure := schedule.prove(r, c, &bounds)
			if failure != nil {
				failure.report()
				return
			}
			for _, phase := range proofs {
				if !yield(i, phase) {
					return
				}
			}
		}
	}
}

func (p taskCycle) valid(checks *taskChecks, bounds *checker, invalid func(ir.Node) bool, failure *phaseFailure) bool {
	if p.wait == nil || checks.waits[p.wait] != p.done || p.wait.Label != nil ||
		p.count < 1 || p.count > maxTasks || len(p.active) == 0 {
		return false
	}
	var count completionCount
	seen := make(map[*ir.GoDeferStmt]bool)
	tree := false
	var parent *mutexAudit
	for _, launch := range p.active {
		if work, ok := launch.(*ir.BlockStmt); ok {
			// Every run starts and ends unlocked. No launch can occur
			// while holding a lock, and no exit may bypass the drain.
			// The package audit independently checks all guards together.
			if parent == nil {
				parent = newMutexAudit(nil)
				parent.fn = bounds.fn
				if typecheck.Target != nil {
					parent.indices = typecheck.Target.OwnershipCellIndices
					parent.helpers = typecheck.Target.OwnershipLockHelpers
				}
			}
			if invalid(work) || !parent.statement(nil, work, false) {
				if parent.bad != nil {
					*failure = phaseFailure{parent.bad, parent.reason}
				}
				return false
			}
			continue
		}
		sites := ir.Nodes{launch}
		loop, ranged := launch.(*ir.RangeStmt)
		var trips *ir.Name
		roots := int64(1)
		if ranged {
			if len(loop.Body) == 0 || loop.Label != nil || loop.X == nil {
				return false
			}
			roots = workerIterations(loop)
			if roots < 0 {
				trips, roots = bounds.taskLimit(workerTrips(loop))
				if trips == nil {
					return false
				}
			}
			if checks.inputs[loop] >= len(loop.Body) {
				return false
			}
			sites = loop.Body[checks.inputs[loop]:]
		}
		// A fixed tree contributes one signal per invocation. A
		// runtime-joined tree contributes just its root's signal.
		for _, n := range sites {
			site, ok := n.(*ir.GoDeferStmt)
			if !ok || site.Op() != ir.OGO || len(site.Init()) != 0 || checks.launches[site] != p.done || seen[site] {
				return false
			}
			seen[site] = true
			size := checks.trees[site]
			if size == 0 {
				size = 1
			} else {
				if size == 1 && !checks.joinsDescendants(site) {
					return false
				}
				tree = true
			}
			if !count.add(trips, roots, size) {
				return false
			}
		}
		if b := checks.batches[loop]; b != nil {
			return ranged && len(p.active) == 1 && len(sites) == 1 && !tree && count.limit == p.count &&
				b.done == p.done && b.tail == p.wait && b.validDrains(loop, p.count, trips != nil, checks)
		}
	}
	// Unsplit launches use the growable worker directory. The inline
	// width limits only a split batch, never a dependency between
	// workers on opposite sides of a directory growth boundary.
	return count.limit == p.count &&
		p.validDrain(checks) && count.matches(p.wait.X, nil)
}

// The completion buffer holds exactly one message per worker. Each
// iteration receives unconditionally, optionally unpacking an indexed
// result. No other operation can advance the drain or bypass the receive.
func (p taskCycle) validDrain(checks *taskChecks) bool {
	return p.validReceiver(checks, p.done)
}

// The receiver is the channel itself in main, or its verified parameter
// in a worker. In both cases the allocation belongs to main.
func (p taskCycle) validReceiver(checks *taskChecks, receiver *ir.Name) bool {
	as, ok := p.done.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != p.done || len(as.Init()) != 1 {
		return false
	}
	decl, ok := as.Init()[0].(*ir.Decl)
	if !ok || decl.X != p.done || decl.Op() != ir.ODCL {
		return false
	}
	mk, ok := as.Y.(*ir.MakeExpr)
	if !ok || mk.Op() != ir.OMAKECHAN || mk.Cap != nil || mk.Len == nil || len(mk.Len.Init()) != 0 || len(mk.Init()) != 0 || bound(mk.Len, -1) != p.count {
		return false
	}
	w := p.wait
	if w.X == nil || w.Key != nil || w.Value != nil || len(w.Init()) != 0 || len(w.X.Init()) != 0 || len(w.Body) == 0 {
		return false
	}
	output := checks.results[p.done]
	rhs := w.Body[0]
	if bind, ok := rhs.(*ir.AssignStmt); ok {
		dst, ok := bind.X.(*ir.Name)
		if !ok || dst == p.done || receiver != p.done || output == nil {
			return false
		}
		if output.indexed == nil {
			if p.count != 1 || !output.validRestore(w.Body, bind, dst) {
				return false
			}
		} else if len(w.Body) == 2 {
			if !bind.Def || dst.Defn != bind || len(bind.Init()) != 1 {
				return false
			}
			decl, ok := bind.Init()[0].(*ir.Decl)
			if !ok || decl.X != dst {
				return false
			}
			store, ok := w.Body[1].(*ir.AssignStmt)
			if !ok || !slices.Contains(checks.stores, store) || store.Def || len(store.Init()) != 0 {
				return false
			}
			if index, ok := store.X.(*ir.IndexExpr); !ok || index.Op() != ir.OINDEX || index.X != output.indexed {
				return false
			}
		} else {
			return false
		}
		rhs = bind.Y
	} else if output != nil || len(w.Body) != 1 {
		return false
	}
	recv, ok := rhs.(*ir.UnaryExpr)
	return ok && recv.Op() == ir.ORECV && recv.X == receiver && len(recv.Init()) == 0
}

// Every iteration drains its own workers. Bracket the loop, including
// the zero-trip case. A return from the parent after the join can bypass
// the final call. The scheduler drains an active cache before retiring main.
func withCycleStacks(r *ir.RangeStmt) ir.Node {
	pos := r.Pos()
	set := func(active bool) ir.Node {
		return typecheck.Call(pos, typecheck.LookupRuntime("ownershipCycleStacks"), ir.Nodes{ir.NewBool(pos, active)}, false)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{set(true), r, set(false)}))
}
