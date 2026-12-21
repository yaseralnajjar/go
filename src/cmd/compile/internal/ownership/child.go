// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"internal/abi/ownershipabi"
)

// Siblings read the same immutable record even if their parent has
// already returned. Each invocation gets a distinct worker slot. A tag
// selects the adapter arm, independent of launch order or worker ID.
type childSite struct {
	stmt     *ir.GoDeferStmt
	target   *ir.Name
	tag      int64
	snapshot bool // pass scalar arguments through the child slot
}

type childLaunch struct {
	sites   []childSite
	arms    []childArm
	indices []childIndex
	count   int64    // upper bound including both sides of each branch
	entry   *ir.Name // first worker that does more than forward its arguments
	group   bool     // the entire body launches leaf workers
	guards  ir.Nodes // nil for an unconditional group
}

// An arm covers a half-open interval of source launch ordinals. Keep
// the list itself as the identity so that exchanging two arms with
// identical callees is detectable after inserting cancellation guards.
type childArm struct {
	body       *ir.Nodes
	first, end int
}

// Visit launch sites in source order. Branches can skip sites, and
// fallthrough can only advance. Record ranges in postorder so their
// iteration counts can be checked before assigning launch ordinals.
func childIntervals(body ir.Nodes, launch func(ir.Node) bool) (arms []childArm, loops []childRange) {
	var next int
	var visit func(*ir.Nodes)
	visit = func(list *ir.Nodes) {
		first := next
		for _, n := range *list {
			if launch(n) {
				next++
				continue
			}
			switch n := n.(type) {
			case *ir.BlockStmt:
				// The reader keeps an explicit block for an else body.
				visit(&n.List)
			case *ir.IfStmt:
				visit(&n.Body)
				visit(&n.Else)
			case *ir.RangeStmt:
				start := next
				visit(&n.Body)
				if next > start {
					loops = append(loops, childRange{n, start, next})
				}
			case *ir.SwitchStmt:
				for _, c := range n.Cases {
					visit(&c.Body)
				}
			}
		}
		if next > first && list != &body {
			arms = append(arms, childArm{list, first, next})
		}
	}
	visit(&body)
	return arms, loops
}

func planChildren(funcs []*ir.Func, local map[*ir.Func]bool, tasks *taskChecks) map[*ir.Func]childLaunch {
	if base.Ctxt.Pkgpath != "main" || len(tasks.launches) != 0 {
		return nil
	}
	var plans map[*ir.Func]childLaunch
	var tags map[*ir.Func]int64
	for _, fn := range funcs {
		if !handoffWorker(fn) || fn.Type().HasShape() || fn.Wrapper() {
			continue
		}
		var plan childLaunch
		var launches []*ir.GoDeferStmt
		var loops []childRange
		plan.arms, loops = childIntervals(fn.Body, func(n ir.Node) bool {
			stmt, ok := n.(*ir.GoDeferStmt)
			if !ok || stmt.Op() != ir.OGO {
				return false
			}
			launches = append(launches, stmt)
			return true
		})
		for _, stmt := range launches {
			child, snapshot := childTarget(fn, stmt)
			if child == nil || !local[child.Func] {
				return nil
			}
			if plans == nil {
				plans = make(map[*ir.Func]childLaunch)
				tags = make(map[*ir.Func]int64)
			}
			tag := tags[child.Func]
			if tag == 0 {
				tag = int64(len(tags)) + 1
				if tag >= ownershipabi.MaxWorkerID {
					return nil
				}
				tags[child.Func] = tag
			}
			plan.sites = append(plan.sites, childSite{stmt: stmt, target: child, tag: tag, snapshot: snapshot})
		}
		if len(plan.sites) != 0 {
			for _, span := range loops {
				if childLimit(span.loop) < 0 || !workerKey(fn, span.loop) {
					return nil
				}
			}
			var ok bool
			plan.indices, ok = childIndices(len(plan.sites), loops)
			if !ok {
				return nil
			}
			plans[fn] = plan
		}
	}
	if len(plans) != 0 {
		for _, fn := range funcs {
			if ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSE }) {
				return nil
			}
		}
	}
	propagateSnapshots(plans)
	if !childCounts(plans) {
		return nil
	}
	return plans
}

// Count each edge, including calls to the same function, but compute
// each subtree size only once. Negative counts mark the active path.
// The work list keeps the compiler stack independent of nesting depth.
func childCounts(plans map[*ir.Func]childLaunch) bool {
	type frame struct {
		fn    *ir.Func
		next  int
		total int64
	}
	var path []frame
	for start, plan := range plans {
		if plan.count != 0 {
			continue
		}
		path = append(path, frame{fn: start})
		for len(path) != 0 {
			top := &path[len(path)-1]
			fn := top.fn
			p := plans[fn]
			if p.count == 0 {
				p.count = -1
				plans[fn] = p
			}
			if top.next < len(p.sites) {
				target := p.sites[top.next].target.Func
				child, ok := plans[target]
				if ok && child.count == 0 {
					path = append(path, frame{fn: target})
					continue
				}
				// Each launch reserves the entire subtree. Both factors fit
				// in 31 bits, including when a branch is never taken.
				launches := p.index(top.next).repeat * (1 + child.count)
				if child.count < 0 || launches >= ownershipabi.MaxWorkerID-top.total {
					return false
				}
				top.total += launches
				top.next++
				continue
			}
			if top.total == 0 {
				return false
			}
			p.count = top.total
			// Starting a sole forwarding child directly preserves the
			// happens-before edge. Never elide a sibling or a defer.
			if len(p.arms) == 0 && len(p.sites) == 1 && !p.sites[0].snapshot && len(fn.Body) == 1 && fn.Body[0] == p.sites[0].stmt && fn.Pragma&ir.Noinline == 0 {
				p.entry = p.sites[0].target
				if next := plans[p.entry.Func].entry; next != nil {
					p.entry = next
				}
			}
			p.guards, p.group = forwardingGroup(fn, p)
			plans[fn] = p
			path = path[:len(path)-1]
		}
	}
	return true
}

// A child reuses its parent's channel handles. If any scalar argument
// differs from the original capture, snapshot all scalar arguments at
// the launch, before the parent can suspend or change a local.
func childTarget(parent *ir.Func, stmt *ir.GoDeferStmt) (*ir.Name, bool) {
	call, ok := stmt.Call.(*ir.CallExpr)
	if !ok || len(stmt.Init()) != 0 || len(call.Init()) != 0 || call.Op() != ir.OCALLFUNC ||
		call.IsDDD || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 {
		return nil, false
	}
	target, ok := call.Fun.(*ir.Name)
	if !ok || target.Class != ir.PFUNC || !handoffWorker(target.Func) || target.Func.Wrapper() ||
		!types.Identical(parent.Type(), target.Type()) || len(call.Args) != parent.Type().NumParams() {
		return nil, false
	}
	snapshot, words := false, 0
	for i, arg := range call.Args {
		param := parent.Type().Param(i)
		if len(arg.Init()) != 0 || !types.IdenticalStrict(param.Type, arg.Type()) {
			return nil, false
		}
		x, ok := arg.(*ir.Name)
		same := ok && param.Nname == x && x.Curfn == parent && x.Class == ir.PPARAM &&
			!x.Addrtaken() && !ir.Reassigned(x)
		if param.Type.IsChan() {
			if !same {
				return nil, false
			}
			continue
		}
		if !scalar(param.Type) {
			return nil, false
		}
		snapshot = snapshot || !same
		words++
	}
	if snapshot && words > 2 {
		return nil, false
	}
	return target, snapshot
}

// An adapter has one arm per child target. If a target can receive a
// private snapshot, all calls to it must supply one. A descendant that
// forwards its parameters must use that snapshot too, even on a path
// where the immediate parent does not change any of the values.
func propagateSnapshots(plans map[*ir.Func]childLaunch) {
	var queue []*ir.Func
	seen := make(map[*ir.Func]bool)
	add := func(fn *ir.Func) {
		if !seen[fn] {
			seen[fn] = true
			queue = append(queue, fn)
		}
	}
	for _, plan := range plans {
		for _, edge := range plan.sites {
			if edge.snapshot {
				add(edge.target.Func)
			}
		}
	}
	if len(queue) == 0 {
		return
	}
	for len(queue) != 0 {
		fn := queue[0]
		queue = queue[1:]
		for _, edge := range plans[fn].sites {
			add(edge.target.Func)
		}
	}
	for _, plan := range plans {
		for i, edge := range plan.sites {
			plan.sites[i].snapshot = seen[edge.target.Func]
		}
	}
}

// Traverse one capture record in source order. A diamond needs only
// one arm for the shared target even though both launches are counted.
func (w *workerPlan) dispatchSites() []workerSite {
	if len(w.children) == 0 {
		return w.sites
	}
	var arms []workerSite
	for _, site := range w.sites {
		if site.group {
			// One logical entry per launch, even when several
			// siblings invoke the same function. No nested launch
			// can refer to this record by a global child tag.
			for i, edge := range w.children[site.target.Func].sites {
				arm := site
				arm.base += int64(i) * ownershipabi.ChildOffset
				arm.target = edge.target
				arms = append(arms, arm)
			}
			continue
		}
		start := len(arms)
		arms = append(arms, site)
		seen := make(map[*ir.Func]bool)
		for i := start; i < len(arms); i++ {
			for _, child := range w.children[arms[i].target.Func].sites {
				if !seen[child.target.Func] {
					seen[child.target.Func] = true
					other := site
					other.base += child.tag * ownershipabi.ChildOffset
					other.target = child.target
					other.snapshot = child.snapshot
					arms = append(arms, other)
				}
			}
		}
	}
	return arms
}
