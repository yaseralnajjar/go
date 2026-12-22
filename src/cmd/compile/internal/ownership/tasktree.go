// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A task may add children to its own nonempty group. Give every
// invocation its own exit signal, including intermediate workers.
// Precount only unconditional registrations. In particular, a bound
// on a conditional launch is insufficient to implement Wait.
func (c *taskChecks) expandTree(pkg *ir.Package, fn *ir.Func, group, done *ir.Name) int64 {
	var receiver *ir.Name
	for _, v := range fn.ClosureVars {
		if v.Outer == group {
			receiver = v
			break
		}
	}
	if receiver == nil {
		return 1
	}
	fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, func(x *ir.Name) bool { return x == receiver })
	size := int64(1)
	for i, stmt := range fn.Body {
		op, n := signalOperation(stmt)
		if n < 1 {
			return 0
		}
		x, method := waitCall(op)
		if x != receiver || method != ".Go" {
			return 0
		}
		child := groupTask(pkg, fn, op.(*ir.CallExpr))
		if child == nil {
			return 0
		}
		pos := op.Pos()
		call := typecheck.Call(pos, child.OClosure, nil, false)
		spawn := ir.NewGoDeferStmt(pos, ir.OGO, call)
		spawn.SetTypecheck(1)
		if loop, ok := stmt.(*ir.RangeStmt); ok {
			loop.Body[0] = spawn
		} else {
			fn.Body[i] = spawn
		}
		ch := ir.NewClosureVar(pos, child, done)
		c.completion[child] = ch
		count := c.expandTree(pkg, child, receiver, ch)
		if count < 1 || count > (maxTasks-size)/n {
			return 0
		}
		size += n * count
	}
	return size
}

// Reconstruct each tree from the lifted functions, independently of the
// source registration count. The only references to a private signal
// parameter must forward it to children. Its send is emitted at exit
// after user defers. Verify the actual drain even if no channel is closed.
func (c *taskChecks) verifyTrees(joins channelJoins, children map[*ir.Func]childLaunch) bool {

	for site, size := range c.trees {
		root := directTarget(site.Call)
		ch := launchParam(site, c.launches[site])
		if ch == nil || ch != c.completion[root] || !joins[site].tree || size != 1+children[root].count {
			return false
		}
		work := []*ir.Func{root}
		for len(work) != 0 {
			fn := work[0]
			work = work[1:]
			plan := children[fn]
			done := c.completion[fn]
			if done == nil || channelReferences(fn)[done] != len(plan.sites) {
				return false
			}
			if len(plan.sites) == 0 {
				if plan.count != 0 {
					return false
				}
				continue
			}
			if !plan.signal || len(plan.sites) != len(fn.Body) || plan.entry != nil || plan.group ||
				plan.indices != nil && len(plan.indices) != len(plan.sites) {
				return false
			}
			remaining := plan.count
			for i, edge := range plan.sites {
				if edge.stmt == nil || edge.target == nil || edge.target.Func == nil || directTarget(edge.stmt.Call) != edge.target.Func {
					return false
				}
				op, n := signalOperation(fn.Body[i])
				signal := launchParam(edge.stmt, done)
				descendants := children[edge.target.Func].count
				if n < 1 || descendants < 0 || descendants >= remaining/n || op != edge.stmt || n != plan.index(i).repeat || signal == nil || signal != c.completion[edge.target.Func] {
					return false
				}
				remaining -= n * (1 + descendants)
				work = append(work, edge.target.Func)
			}
			if remaining != 0 {
				return false
			}
		}
	}
	return true
}
