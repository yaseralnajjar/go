// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"internal/abi/ownershipabi"
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// WaitGroup uses a signed 32-bit counter. Keep the source count separate
// from the number of physical slots needed to run a batch.
const maxTasks = math.MaxInt32

// An isolated range followed by Wait can drain the private result channel
// at each full batch. At the start of iteration i, i%InlineWorkers captures
// are outstanding. The next store thus always uses a free slot. The range
// and every value sent to a worker keep their original index.
type taskBatch struct {
	limit      int64
	done       *ir.Name
	full, tail *ir.RangeStmt
	loop       *ir.RangeStmt
	slot       *ir.Name
	gate       *ir.IfStmt
}

// A drain must not prevent a later task from running. In particular,
// channel isolation alone cannot rule out spinning on an atomic set by
// that task. Accept only finite ranges and acyclic local calls. Check
// before introducing any compiler-generated communication.
func independentTask(task *ir.Func) bool {
	checked := make(map[*ir.Func]bool)
	var visit func(*ir.Func) bool
	visit = func(fn *ir.Func) bool {
		if ok, seen := checked[fn]; seen {
			return ok
		}
		checked[fn] = false // a back edge has no progress proof
		if ir.Any(fn, func(n ir.Node) bool {
			switch n.Op() {
			case ir.OFOR, ir.OGOTO, ir.OGO, ir.OCLOSURE, ir.ODEFER, ir.OSELECT, ir.OSEND, ir.ORECV, ir.OCALLINTER:
				return true
			case ir.ORANGE:
				t := n.(*ir.RangeStmt).X.Type()
				return !t.IsInteger() && !t.IsSlice() && !t.IsArray() && !t.IsString()
			case ir.OCALLFUNC:
				if x, _ := syncReceiver(n.(*ir.CallExpr)); x != nil && atomicType(x.Type()) {
					return false
				}
				target := directTarget(n)
				if target == nil {
					return true
				}
				if target.Sym().Pkg.Path == "sync/atomic" && atomicSignature(target.Sym().Name, target.Type()) {
					return false
				}
				return !concreteBody(target) || !visit(target)
			}
			return false
		}) {
			return false
		}
		checked[fn] = true
		return true
	}
	return visit(task)
}

func (g *taskGroup) batchWait(call ir.Node, checks *taskChecks, count int64, trips ir.Node) ir.Node {
	pos := call.Pos()
	width := int64(ownershipabi.InlineWorkers)
	wait := func(n ir.Node) *ir.RangeStmt {
		body := g.receive(pos, checks, count)
		return typecheck.Stmt(ir.NewRangeStmt(pos, nil, nil, n, body, false)).(*ir.RangeStmt)
	}
	tripsLit := func(n int64) ir.Node { return ir.NewBasicLit(pos, types.Types[types.TINT], constant.MakeInt64(n)) }
	remaining := tripsLit(count % width)
	if trips.Op() == ir.ONAME {
		// A negative bound and its remainder both execute zero times.
		remaining = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OMOD, trips, ir.NewInt(pos, width)))
	}
	b := &taskBatch{limit: count, done: g.done, full: wait(tripsLit(width)), tail: wait(remaining)}
	if checks.batches == nil {
		checks.batches = make(map[*ir.RangeStmt]*taskBatch)
	}
	checks.batches[g.batch] = b
	g.batch = nil
	return b.tail
}

// Validate the actual launch, buffer and both drains before limiting the
// capture array. No launch may share a user-visible channel or overlap
// another group, including one with outstanding ordinary goroutines.
func (b *taskBatch) valid(loop *ir.RangeStmt, next ir.Node, site *workerSite, checks *taskChecks) bool {
	key, ok := site.index.(*ir.Name)
	if !ok || key.Addrtaken() || key.IsClosureVar() || !key.Type().IsInteger() ||
		loop == nil || loop.X == nil || loop.Label != nil || len(loop.Body) != 1 || loop.Body[0] != site.stmt ||
		loop.Key != key || site.dynamic != nil && site.dynamic != loop ||
		b.done == nil || checks.launches[site.stmt] != b.done || b.tail != next {
		return false
	}
	return b.validDrains(loop, site.count, site.dynamic != nil, checks)
}

// A repeated batch has two backedges. The inner one reuses a capture
// slot after a full drain. The outer one must also account for the tail.
func (b *taskBatch) validDrains(loop *ir.RangeStmt, count int64, dynamic bool, checks *taskChecks) bool {
	if b.limit != count || count <= ownershipabi.InlineWorkers || count > maxTasks ||
		b.done == nil || checks.waits[b.tail] != b.done ||
		b.full == nil || b.tail == nil || b.full == b.tail || b.full.Label != nil || b.tail.Label != nil {
		return false
	}
	for _, wait := range []*ir.RangeStmt{b.full, b.tail} {
		d := taskCycle{done: b.done, count: ownershipabi.InlineWorkers, wait: wait}
		if !d.validDrain(checks) {
			return false
		}
	}
	if bound(b.full.X, -1) != ownershipabi.InlineWorkers {
		return false
	}
	if !dynamic {
		return workerIterations(loop) == b.limit && bound(b.tail.X, -1) == b.limit%ownershipabi.InlineWorkers
	}
	mod, ok := b.tail.X.(*ir.BinaryExpr)
	return ok && mod.Op() == ir.OMOD && mod.X != nil && mod.X.Op() == ir.ONAME && mod.X == workerTrips(loop) &&
		mod.Y != nil && len(mod.Y.Init()) == 0 && bound(mod.Y, -1) == ownershipabi.InlineWorkers
}

func batchIndex(index ir.Node) ir.Node {
	pos := index.Pos()
	i := typecheck.Conv(index, types.Types[types.TINT])
	return typecheck.Expr(ir.NewBinaryExpr(pos, ir.OAND, i, ir.NewInt(pos, ownershipabi.InlineWorkers-1)))
}

func (b *taskBatch) split(fn *ir.Func, loop *ir.RangeStmt) {
	pos := loop.Pos()
	b.loop = loop
	b.slot = typecheck.TempAt(pos, fn, types.Types[types.TINT])
	last := ir.NewBinaryExpr(pos, ir.OEQ, b.slot, ir.NewInt(pos, ownershipabi.InlineWorkers-1))
	b.gate = typecheck.Stmt(ir.NewIfStmt(pos, last, ir.Nodes{b.full}, nil)).(*ir.IfStmt)
	loop.Body.Append(b.gate)
}

// Check the lowered launch against its drain. Capture stores, dispatch
// and the branch must all use one snapshot, taken before any arguments.
// No other statement can write the slot or bypass the branch.
func (b *taskBatch) validSplit(w *workerPlan, site *workerSite) bool {
	const mask = ownershipabi.InlineWorkers - 1
	r, g := b.loop, b.gate
	if r == nil || g == nil || r.Key == nil || r.Key != site.index || len(r.Body) != 2 || r.Body[1] != g ||
		len(g.Init()) != 0 || len(g.Body) != 1 || g.Body[0] != b.full || len(g.Else) != 0 ||
		site.count != ownershipabi.InlineWorkers || b.slot == nil || !b.slot.AutoTemp() || b.slot.Addrtaken() || b.slot.Type() != types.Types[types.TINT] {
		return false
	}
	cond, ok := g.Cond.(*ir.BinaryExpr)
	if !ok || cond.Op() != ir.OEQ || len(cond.Init()) != 0 || cond.X != b.slot || bound(cond.Y, -1) != mask || len(cond.Y.Init()) != 0 {
		return false
	}
	body, ok := r.Body[0].(*ir.BlockStmt)
	if !ok || len(body.Init()) != 0 || len(body.List) < 2 {
		return false
	}
	save, ok := body.List[0].(*ir.AssignStmt)
	if !ok || save.X != b.slot || len(save.Init()) != 0 {
		return false
	}
	and, ok := save.Y.(*ir.BinaryExpr)
	if !ok || and.Op() != ir.OAND || len(and.Init()) != 0 || bound(and.Y, -1) != mask || len(and.Y.Init()) != 0 {
		return false
	}
	key := and.X
	if conv, ok := key.(*ir.ConvExpr); ok {
		if conv.Op() != ir.OCONV && conv.Op() != ir.OCONVNOP || conv.Type() != b.slot.Type() || len(conv.Init()) != 0 {
			return false
		}
		key = conv.X
	}
	return key == r.Key && w.validBatchLaunch(body.List[1:], site, b.slot)
}
