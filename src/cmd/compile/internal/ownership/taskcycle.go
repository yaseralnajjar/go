// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"internal/abi/ownershipabi"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A cycle reuses the same capture slots and private completion channel.
// The launch and its complete drain must be inseparable on every backedge.
type taskCycle struct {
	launch ir.Node
	wait   *ir.RangeStmt
	done   *ir.Name
	count  int64
	shares []*ir.OwnershipShare
	after  ir.Nodes // original parent statements following the join
}

// workerRoot identifies the same launch and its two possible range
// bindings during capture analysis and literal lifting. The outer loop
// never multiplies the number of simultaneously live workers.
func (c *taskChecks) workerRoot(stmt ir.Node) (site *ir.GoDeferStmt, loop, outer *ir.RangeStmt) {
	if r, ok := stmt.(*ir.RangeStmt); ok {
		if cycle, ok := c.cycles[r]; ok {
			outer, stmt = r, cycle.launch
		}
	}
	site, loop = workerLaunch(stmt)
	return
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
		x := groupDecl(fn, r.Body[0])
		if x == nil {
			continue
		}
		if y, _ := cycleJoin(r.Body[1:]); x != y {
			continue
		}
		body = append(body, fn.Body[start:i]...)
		body = append(body, r.Body[0])
		r.Body = r.Body[1:]
		start = i
	}
	if body != nil {
		fn.Body = append(body, fn.Body[start:]...)
	}
}

// The registration (if present), launch and join are an unconditional
// prefix. The next iteration cannot start until the join completes.
func cycleJoin(body ir.Nodes) (*ir.Name, int) {
	if len(body) < 2 {
		return nil, 0
	}
	i := 1
	first, op := waitCall(body[0])
	if op == ".Add" {
		i++
	}
	if i >= len(body) {
		return nil, 0
	}
	x, op := waitCall(body[i])
	if op != ".Wait" || i == 2 && x != first {
		return nil, 0
	}
	return x, i
}

func (groups taskGroups) cycle(n ir.Node) (*ir.RangeStmt, *taskGroup, int) {
	r, ok := n.(*ir.RangeStmt)
	if !ok || !cycleRange(r) {
		return nil, nil, 0
	}
	x, i := cycleJoin(r.Body)
	return r, groups[x], i
}

func (c *taskChecks) finishCycle(r *ir.RangeStmt, g *taskGroup, i int) {
	phase := taskCycle{launch: r.Body[i-1], done: g.done, count: g.launched, after: slices.Clone(r.Body[i+1:])}
	wait, ok := g.wait(r.Body[i], c).(*ir.RangeStmt)
	if !ok {
		return
	}
	phase.wait = wait
	r.Body = phase.body()
	if c.cycles == nil {
		c.cycles = make(map[*ir.RangeStmt]taskCycle)
	}
	c.cycles[r] = phase
}

// Every generation publishes the current parent values. No parent
// continuation or loop backedge can precede the matching acquisitions.
func (p taskCycle) body() ir.Nodes {
	body := make(ir.Nodes, 0, 2*len(p.shares)+2+len(p.after))
	for _, s := range p.shares {
		body = append(body, s.Publish)
	}
	body = append(body, p.launch, p.wait)
	for _, s := range p.shares {
		body = append(body, s.Acquire)
	}
	return append(body, p.after...)
}

// Check the actual loop and drain before assigning a reusable worker
// interval. A shorter drain could allow the next iteration to resume
// while a worker still has access to its argument snapshot.
func (p taskCycle) valid(r *ir.RangeStmt, checks *taskChecks, bounds *checker) bool {
	if !cycleRange(r) || !slices.Equal(r.Body, p.body()) ||
		p.done == nil || p.wait == nil || checks.waits[p.wait] != p.done || p.wait.Label != nil ||
		p.count < 1 || p.count > maxTasks {
		return false
	}
	// Only the parent may run this continuation. It cannot introduce
	// another launch or access the private completion channel.
	for _, stmt := range p.after {
		if ir.Any(stmt, func(n ir.Node) bool { return n == p.done || n.Op() == ir.OGO || n.Op() == ir.OCLOSURE }) {
			return false
		}
	}
	stmt := p.launch
	loop, ranged := stmt.(*ir.RangeStmt)
	var trips *ir.Name
	roots := int64(1)
	if ranged {
		if len(loop.Body) != 1 || loop.Label != nil || loop.X == nil {
			return false
		}
		n := workerIterations(loop)
		if n < 0 {
			trips, n = bounds.taskLimit(workerTrips(loop))
			if trips == nil {
				return false
			}
		}
		roots = n
		stmt = loop.Body[0]
	}
	spawn, ok := stmt.(*ir.GoDeferStmt)
	if !ok || spawn.Op() != ir.OGO || len(spawn.Init()) != 0 || checks.launches[spawn] != p.done {
		return false
	}
	// Only roots use the reusable capture array. Every descendant
	// contributes a completion to the same private drain. The tree
	// audit checks that multiplicity against the lifted worker bodies.
	size := checks.trees[spawn]
	b := checks.batches[loop]
	if size != 0 {
		if size < 2 || b != nil || trips != nil || roots < 1 || roots > maxTasks/size || roots*size != p.count {
			return false
		}
	} else if roots != p.count {
		return false
	}
	if b != nil {
		if !ranged || b.done != p.done || b.tail != p.wait || !b.validDrains(loop, p.count, trips != nil, checks) {
			return false
		}
	} else {
		if size == 0 && p.count > ownershipabi.InlineWorkers || !p.validDrain(checks) {
			return false
		}
		if trips != nil && p.wait.X != trips || trips == nil && bound(p.wait.X, -1) != p.count {
			return false
		}
	}
	return true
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
	if w.X == nil || w.Key != nil || w.Value != nil || len(w.Init()) != 0 || len(w.X.Init()) != 0 || len(w.Body) == 0 || len(w.Body) > 2 {
		return false
	}
	rhs := w.Body[0]
	if bind, ok := rhs.(*ir.AssignStmt); ok {
		dst, ok := bind.X.(*ir.Name)
		if !ok || dst == p.done || receiver != p.done {
			return false
		}
		if len(w.Body) == 2 {
			if !bind.Def || dst.Defn != bind || len(bind.Init()) != 1 {
				return false
			}
			decl, ok := bind.Init()[0].(*ir.Decl)
			if !ok || decl.X != dst {
				return false
			}
			store, ok := w.Body[1].(*ir.AssignStmt)
			if !ok || !slices.Contains(checks.stores, store) || store.Def || len(store.Init()) != 0 || store.X == nil || store.X.Op() != ir.OINDEX {
				return false
			}
		} else if bind.Def || len(bind.Init()) != 0 {
			return false
		}
		rhs = bind.Y
	} else if len(w.Body) != 1 {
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
