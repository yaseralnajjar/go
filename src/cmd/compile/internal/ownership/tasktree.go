// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Keep source registration sites through closure lifting. The child
// launch planner independently rebuilds the intervals from lifted IR.
type registration struct {
	site  *ir.GoDeferStmt
	loop  *ir.RangeStmt
	limit int64
}

// A fixed tree sends one completion per invocation. When the shape
// depends on control flow, only the root signals. It must first join
// all actual descendants. The static bound still prevents worker ID
// overflow, but cannot serve as the number of signals to wait for.
type taskTree struct {
	pkg     *ir.Package
	checks  *taskChecks
	members []*ir.Func
	dynamic bool
}

func (c *taskChecks) expandTree(pkg *ir.Package, fn *ir.Func, group *ir.Name) int64 {
	t := taskTree{pkg: pkg, checks: c}
	size := t.expand(fn, group)
	if size > 1 && t.dynamic {
		if c.joinRoot == nil {
			c.joinRoot = make(map[*ir.Func]*ir.Func)
		}
		for _, member := range t.members {
			c.joinRoot[member] = fn
		}
	}
	return size
}

func (t *taskTree) expand(fn *ir.Func, group *ir.Name) int64 {
	t.members = append(t.members, fn)
	for i, v := range fn.ClosureVars {
		if v.Outer != group {
			continue
		}
		// All uses of the group must register checked children. In
		// particular a task cannot wait on its own completion.
		p := taskParent{tree: t, fn: fn, receiver: v, size: 1}
		if !p.lower(fn.Body, nil, 1) || p.size == 1 || anyWithHidden(fn, func(n ir.Node) bool { return n == v }) {
			return 0
		}
		fn.ClosureVars = slices.Delete(fn.ClosureVars, i, i+1)
		return p.size
	}
	return 1
}

type taskParent struct {
	tree     *taskTree
	fn       *ir.Func
	receiver *ir.Name
	size     int64 // upper bound on activations including the parent
}

// Visit the same control-flow regions as childIntervals. A branch
// reserves room for either path. The scheduler counts only launches
// actually taken. The lifted body is checked again by planChildren.
func (p *taskParent) lower(body ir.Nodes, loop *ir.RangeStmt, limit int64) bool {
	for i, stmt := range body {
		switch n := stmt.(type) {
		case *ir.IfStmt:
			p.tree.dynamic = true
			if !p.lower(n.Body, loop, limit) || !p.lower(n.Else, loop, limit) {
				return false
			}
		case *ir.BlockStmt:
			p.tree.dynamic = true
			if !p.lower(n.List, loop, limit) {
				return false
			}
		case *ir.SwitchStmt:
			p.tree.dynamic = true
			for _, clause := range n.Cases {
				if !p.lower(clause.Body, loop, limit) {
					return false
				}
			}
		case *ir.RangeStmt:
			m := childLimit(n)
			if m < 1 || m > maxTasks/limit {
				return false
			}
			if _, count := signalOperation(n); loop != nil || count != m {
				p.tree.dynamic = true
			}
			if !p.lower(n.Body, n, limit*m) {
				return false
			}
		default:
			if x, method := waitCall(stmt); x != p.receiver || method != ".Go" {
				// An ordinary statement may exit before a later launch.
				p.tree.dynamic = true
				continue
			}
			site := p.register(stmt.(*ir.CallExpr), loop, limit)
			if site == nil {
				return false
			}
			body[i] = site
		}
	}
	return true
}

func (p *taskParent) register(call *ir.CallExpr, loop *ir.RangeStmt, limit int64) *ir.GoDeferStmt {
	child := groupTask(p.tree.pkg, p.fn, call)
	if child == nil {
		return nil
	}
	pos := call.Pos()
	c := p.tree.checks
	c.completion[child] = ir.NewClosureVar(pos, child, c.completion[p.fn])
	count := p.tree.expand(child, p.receiver)
	if count < 1 || count > (maxTasks-p.size)/limit {
		return nil
	}
	p.size += limit * count
	spawn := ir.NewGoDeferStmt(pos, ir.OGO, typecheck.Call(pos, child.OClosure, nil, false))
	spawn.SetTypecheck(1)
	if c.registrations == nil {
		c.registrations = make(map[*ir.Func][]registration)
	}
	c.registrations[p.fn] = append(c.registrations[p.fn], registration{spawn, loop, limit})
	return spawn
}

func (c *taskChecks) joinsDescendants(site *ir.GoDeferStmt) bool {
	if len(c.joinRoot) == 0 || site.Call == nil {
		return false
	}
	root := directTarget(site.Call)
	return root != nil && c.joinRoot[root] == root
}

// Reconstruct each tree from the lifted functions, independently of the
// source registration count. The only references to a private signal
// parameter must forward it to children. Its send is emitted at exit
// after user defers. Verify the actual drain even if no channel is closed.
func (c *taskChecks) verifyTrees(joins channelJoins, children map[*ir.Func]childLaunch) bool {
	for site, size := range c.trees {
		root := directTarget(site.Call)
		ch := launchParam(site, c.launches[site])
		family := c.joinRoot[root]
		joined := family != nil
		if ch == nil || ch != c.completion[root] || !joins[site].tree || children[root].stream || children[root].count < 1 {
			return false
		}
		if joined && (family != root || size != 1) || !joined && size != 1+children[root].count {
			return false
		}
		work := []*ir.Func{root}
		for len(work) != 0 {
			fn := work[0]
			work = work[1:]
			plan := children[fn]
			done := c.completion[fn]
			if c.joinRoot[fn] != family {
				return false
			}
			if done == nil || channelReferences(fn)[done] != len(plan.sites) {
				return false
			}
			if len(plan.sites) == 0 {
				if plan.count != 0 {
					return false
				}
				continue
			}
			if !plan.signal || !joined && len(plan.sites) != len(fn.Body) || plan.entry != nil || plan.group ||
				plan.indices != nil && len(plan.indices) != len(plan.sites) {
				return false
			}
			remaining := plan.count
			for i, edge := range plan.sites {
				if edge.stmt == nil || edge.target == nil || edge.target.Func == nil || directTarget(edge.stmt.Call) != edge.target.Func {
					return false
				}
				n := plan.index(i).repeat
				if joined {
					edges := c.registrations[fn]
					if len(edges) != len(plan.sites) || edges[i].site != edge.stmt || edges[i].limit != n {
						return false
					}
				} else {
					if op, k := signalOperation(fn.Body[i]); op != edge.stmt || k != n {
						return false
					}
				}
				signal := launchParam(edge.stmt, done)
				descendants := children[edge.target.Func].count
				if n < 1 || descendants < 0 || descendants >= remaining/n || signal == nil || signal != c.completion[edge.target.Func] {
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
