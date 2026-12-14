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
		if !ok || !cycleRange(r) || len(r.Body) < 3 || len(r.Body) > 4 {
			continue
		}
		x := groupDecl(fn, r.Body[0])
		if x == nil {
			continue
		}
		if y, op := waitCall(r.Body[len(r.Body)-1]); op != ".Wait" || x != y {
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

// Accept a single launch site (possibly an inner range), an optional
// registration and an unconditional Wait. The group itself was declared
// outside the loop. Other uses still go through the ordinary group checks.
func (groups taskGroups) cycle(n ir.Node) (*ir.RangeStmt, *taskGroup) {
	r, ok := n.(*ir.RangeStmt)
	if !ok || !cycleRange(r) || len(r.Body) < 2 || len(r.Body) > 3 {
		return nil, nil
	}
	x, op := waitCall(r.Body[len(r.Body)-1])
	if op != ".Wait" || groups[x] == nil {
		return nil, nil
	}
	if len(r.Body) == 3 {
		y, op := waitCall(r.Body[0])
		if y != x || op != ".Add" {
			return nil, nil
		}
	}
	return r, groups[x]
}

func (c *taskChecks) finishCycle(r *ir.RangeStmt, g *taskGroup) {
	i := len(r.Body) - 1
	phase := taskCycle{launch: r.Body[i-1], done: g.done, count: g.launched}
	wait, ok := g.wait(r.Body[i], c).(*ir.RangeStmt)
	if !ok {
		return
	}
	phase.wait = wait
	r.Body = ir.Nodes{phase.launch, phase.wait}
	if c.cycles == nil {
		c.cycles = make(map[*ir.RangeStmt]taskCycle)
	}
	c.cycles[r] = phase
}

// Check the actual loop and drain before assigning a reusable worker
// interval. A shorter drain could allow the next iteration to resume
// while a worker still has access to its argument snapshot.
func (p taskCycle) valid(r *ir.RangeStmt, checks *taskChecks, bounds *checker) bool {
	if !cycleRange(r) || len(r.Body) != 2 || r.Body[0] != p.launch || r.Body[1] != p.wait ||
		p.done == nil || p.wait == nil || checks.waits[p.wait] != p.done || p.wait.Label != nil ||
		p.count < 1 || p.count > ownershipabi.MaxWorkers || !p.validDrain(checks) {
		return false
	}
	stmt := p.launch
	if loop, ok := stmt.(*ir.RangeStmt); ok {
		if len(loop.Body) != 1 || loop.Label != nil || loop.X == nil {
			return false
		}
		if n := workerIterations(loop); n >= 0 {
			if n != p.count || bound(p.wait.X, -1) != n {
				return false
			}
		} else if x, limit := bounds.taskLimit(loop.X); loop.Value != nil || x == nil || p.wait.X != x || limit != p.count {
			return false
		}
		stmt = loop.Body[0]
	} else if p.count != 1 || bound(p.wait.X, -1) != 1 {
		return false
	}
	spawn, ok := stmt.(*ir.GoDeferStmt)
	return ok && spawn.Op() == ir.OGO && len(spawn.Init()) == 0 && checks.launches[spawn] == p.done
}

// The completion buffer holds exactly one message per worker. Each
// iteration receives unconditionally, optionally unpacking an indexed
// result. No other operation can advance the drain or bypass the receive.
func (p taskCycle) validDrain(checks *taskChecks) bool {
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
		if !ok || dst == p.done {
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
	return ok && recv.Op() == ir.ORECV && recv.X == p.done && len(recv.Init()) == 0
}

// Every iteration drains its own workers. Bracket the loop, including
// the zero-trip case, so no stack reservations survive a normal exit.
func withCycleStacks(r *ir.RangeStmt) ir.Node {
	pos := r.Pos()
	set := func(active bool) ir.Node {
		return typecheck.Call(pos, typecheck.LookupRuntime("ownershipCycleStacks"), ir.Nodes{ir.NewBool(pos, active)}, false)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{set(true), r, set(false)}))
}
