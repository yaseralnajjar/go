// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// DropPlan retains the inferred origins of private allocations with a
// last use in a branch. The frame and exit checks run on the original
// schedule. Placement can shorten those lifetimes, never extend them.
type DropPlan []branchLifetimes

type branchLifetimes struct {
	fn   *ir.Func
	life localLifetimes
}

// Place runs after frame verification and before cloning checked bodies.
// Escape analysis and scalar replacement may have removed a candidate.
// Only operate on the surviving, independently checked schedule.
func (plan DropPlan) Place() {
	for _, part := range plan {
		fn, life := part.fn, part.life
		if life.verify(fn.Body) != "" {
			continue
		}
		var changed bool
		ir.Visit(fn, func(n ir.Node) {
			statementLists(n, func(body *ir.Nodes) {
				if life.splitDrops(body) {
					changed = true
				}
			})
		})
		if changed {
			if problem := life.verify(fn.Body); problem != "" {
				reject(fn, "branch lifetime verification failed: "+problem)
			}
		}
	}
}

// A release after a join belongs on both normal edges. Compute all
// last accesses in one traversal of the arm. Keep nested statements
// intact, including failure paths and jumps to enclosing cleanups.
type dropArm struct {
	body    *ir.Nodes
	last    map[*ir.Name]int
	barrier int
	exits   bool
	before  map[int]ir.Nodes
}

func (life localLifetimes) arm(body *ir.Nodes) *dropArm {
	a := &dropArm{body: body, last: make(map[*ir.Name]int)}
	// A terminal arm has already discharged the obligation on its
	// own exit. Never insert an unreachable second release.
	if exitsArm(*body) || leavesIteration(*body) {
		a.exits = true
		a.barrier = len(*body)
		return a
	}
	for i, stmt := range *body {
		var visit func(ir.Node) bool
		visit = func(n ir.Node) bool {
			switch n.Op() {
			case ir.ONAME:
				if x := life.roots[n.(*ir.Name)]; x != nil {
					a.last[x] = i + 1
				}
				return false
			case ir.ORETURN, ir.OBREAK, ir.OCONTINUE, ir.OGOTO, ir.OFALL:
				a.barrier = i + 1
				return false
			}
			return ir.DoChildrenWithHidden(n, visit)
		}
		visit(stmt)
	}
	return a
}

func (a *dropArm) after(x *ir.Name) int {
	return max(a.last[x], a.barrier)
}

func (a *dropArm) add(at int, drop ir.Node) {
	if a.before == nil {
		a.before = make(map[int]ir.Nodes)
	}
	a.before[at] = append(a.before[at], drop)
}

func (a *dropArm) apply() {
	if len(a.before) == 0 {
		return
	}
	var out ir.Nodes
	for i, n := range *a.body {
		out = append(out, a.before[i]...)
		out = append(out, n)
	}
	*a.body = append(out, a.before[len(*a.body)]...)
}

// Require the original adjacency even after other lowering passes.
// Build both schedules before editing either arm, preserving the
// original cleanup order for obligations with the same last access.
func (life localLifetimes) splitDrops(body *ir.Nodes) bool {
	list := *body
	write := 0
	for i := 0; i < len(list); {
		n := list[i]
		list[write] = n
		write++
		i++
		branch, ok := n.(*ir.IfStmt)
		if !ok || i == len(list) || life.branches[list[i]] != branch {
			continue
		}
		left, right := life.arm(&branch.Body), life.arm(&branch.Else)
		for i < len(list) && life.branches[list[i]] == branch {
			drop := list[i]
			i++
			x := life.drops[drop]
			l, r := left.after(x), right.after(x)
			if l == len(branch.Body) && r == len(branch.Else) {
				list[write] = drop
				write++
				continue
			}
			switch {
			case left.exits:
				right.add(r, drop)
			case right.exits:
				left.add(l, drop)
			default:
				other := ir.DeepCopy(drop.Pos(), drop)
				life.drops[other] = x
				life.branches[other] = branch
				if x.Type().IsMap() {
					life.tables[other] = x
				}
				left.add(l, drop)
				right.add(r, other)
			}
		}
		left.apply()
		right.apply()
	}
	if write == len(list) {
		return false
	}
	clear(list[write:])
	*body = list[:write]
	return true
}
