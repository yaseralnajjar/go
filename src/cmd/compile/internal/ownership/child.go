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

// One direct launch may forward the parent's original channel handles
// and scalar arguments. The adapter can then read the same immutable
// capture record, even after the parent's stack has been reclaimed.
// The launch graph must be acyclic. No join may recycle the record
// and no close may depend on a count of direct senders.
type childLaunch struct {
	stmt   *ir.GoDeferStmt
	target *ir.Name
	depth  int64    // maximum additional slots per invocation
	entry  *ir.Name // first worker that does more than forward its arguments
}

func planChildren(funcs []*ir.Func, local map[*ir.Func]bool, tasks *taskChecks) map[*ir.Func]childLaunch {
	if base.Ctxt.Pkgpath != "main" || len(tasks.launches) != 0 {
		return nil
	}
	var plans map[*ir.Func]childLaunch
	for _, fn := range funcs {
		if !handoffWorker(fn) || fn.Type().HasShape() || fn.Wrapper() {
			continue
		}
		for _, n := range fn.Body {
			stmt, ok := n.(*ir.GoDeferStmt)
			if !ok || stmt.Op() != ir.OGO {
				continue
			}
			child := forwardedChild(fn, stmt)
			if child == nil || !local[child.Func] {
				continue
			}
			if plans == nil {
				plans = make(map[*ir.Func]childLaunch)
			}
			plans[fn] = childLaunch{stmt: stmt, target: child}
			break // every other launch is rejected by spawn
		}
	}
	if len(plans) != 0 {
		for _, fn := range funcs {
			if ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSE }) {
				return nil
			}
		}
	}
	if !childDepths(plans) {
		return nil
	}
	return plans
}

// Each parent has one outgoing edge. Mark the active path with -1,
// then propagate depths back from the first leaf or known suffix.
// Using a work list keeps compiler stack use independent of chain length.
func childDepths(plans map[*ir.Func]childLaunch) bool {
	var path []*ir.Func
	for start := range plans {
		path = path[:0]
		fn := start
		var depth int64
		for {
			child, ok := plans[fn]
			if !ok || child.depth > 0 {
				depth = child.depth
				break
			}
			if child.depth < 0 {
				return false
			}
			child.depth = -1
			plans[fn] = child
			path = append(path, fn)
			fn = child.target.Func
		}
		for i := len(path) - 1; i >= 0; i-- {
			depth++
			if depth >= ownershipabi.MaxWorkerID {
				return false
			}
			child := plans[path[i]]
			child.depth = depth
			// A body consisting solely of the checked forwarding go
			// statement has no observable work of its own. Its caller
			// already captured these exact values. Starting the callee
			// directly preserves the happens-before edge and lifetime.
			// Stop at the first other statement, even a deferred call.
			fn := path[i]
			if len(fn.Body) == 1 && fn.Body[0] == child.stmt && fn.Pragma&ir.Noinline == 0 {
				child.entry = child.target
				if next := plans[child.target.Func].entry; next != nil {
					child.entry = next
				}
			}
			plans[fn] = child
		}
	}
	return true
}

func forwardedChild(parent *ir.Func, stmt *ir.GoDeferStmt) *ir.Name {
	call, ok := stmt.Call.(*ir.CallExpr)
	if !ok || len(stmt.Init()) != 0 || len(call.Init()) != 0 || call.Op() != ir.OCALLFUNC ||
		call.IsDDD || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 {
		return nil
	}
	target, ok := call.Fun.(*ir.Name)
	if !ok || target.Class != ir.PFUNC || !handoffWorker(target.Func) || target.Func.Wrapper() ||
		!types.Identical(parent.Type(), target.Type()) || len(call.Args) != parent.Type().NumParams() {
		return nil
	}
	for i, arg := range call.Args {
		x, ok := arg.(*ir.Name)
		if !ok || parent.Type().Param(i).Nname != x || x.Curfn != parent || x.Class != ir.PPARAM ||
			x.Addrtaken() || ir.Reassigned(x) || !x.Type().IsChan() && !scalar(x.Type()) {
			return nil
		}
	}
	return target
}

// The child's arm has the same field and subscript as its parent.
// Give it a disjoint logical ID range, independent of scheduling order.
func (w *workerPlan) dispatchSites() []workerSite {
	if len(w.children) == 0 {
		return w.sites
	}
	var arms []workerSite
	for _, site := range w.sites {
		arms = append(arms, site)
		for child := w.children[site.target.Func]; child.target != nil; child = w.children[site.target.Func] {
			site.base += ownershipabi.ChildOffset
			site.target = child.target
			arms = append(arms, site)
		}
	}
	return arms
}
