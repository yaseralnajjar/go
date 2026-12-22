// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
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

// A variable group occupies a phase by itself. Its channel reserves
// space for the upper bound, but Wait must drain exactly the workers
// that started. Clamp before conversion (even MinInt64 means no roots)
// and multiply as int, never in the possibly narrow range key type.
// The checked product of the upper bound and size fits in maxTasks.
func completionTrips(roots *ir.Name, size int64) ir.Node {
	if size == 0 {
		return roots
	}
	pos := roots.Pos()
	zero := ir.NewBasicLit(pos, roots.Type(), constant.MakeInt64(0))
	n := typecheck.Expr(ir.NewCallExpr(pos, ir.OMAX, nil, ir.Nodes{roots, zero}))
	return typecheck.Expr(ir.NewBinaryExpr(pos, ir.OMUL, typecheck.Conv(n, types.Types[types.TINT]), ir.NewInt(pos, size)))
}

// Match the actual wait against the immutable launch operand and the
// independently counted tree. Checking the capacity alone would allow
// a short drain to publish values while descendants are still running.
func validCompletionTrips(n ir.Node, roots *ir.Name, size int64) bool {
	if roots == nil || !roots.Type().IsInteger() || len(roots.Init()) != 0 {
		return false
	}
	if size == 0 {
		return n == roots
	}
	product, ok := n.(*ir.BinaryExpr)
	if !ok || product.Op() != ir.OMUL || size < 2 || size > maxTasks ||
		product.X == nil || product.Type() != types.Types[types.TINT] || product.RType != nil || len(product.Init()) != 0 ||
		bound(product.Y, -1) != size || len(product.Y.Init()) != 0 {
		return false
	}
	x := product.X
	if conv, ok := x.(*ir.ConvExpr); ok {
		if conv.Op() != ir.OCONV && conv.Op() != ir.OCONVNOP || conv.Type() != product.Type() || conv.X == nil || !bareConversion(conv) {
			return false
		}
		x = conv.X
	} else if x.Type() != product.Type() {
		return false
	}
	clamp, ok := x.(*ir.CallExpr)
	return ok && clamp.Op() == ir.OMAX && clamp.Type() == roots.Type() && len(clamp.Init()) == 0 &&
		clamp.Fun == nil && !clamp.GoDefer && !clamp.IsDDD && !clamp.Reshape && clamp.RType == nil &&
		clamp.DeferAt == nil && len(clamp.KeepAlive) == 0 && len(clamp.Args) == 2 &&
		clamp.Args[0] == roots && bound(clamp.Args[1], -1) == 0 && len(clamp.Args[1].Init()) == 0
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
