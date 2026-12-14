// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A missing entry is acyclic. A false entry belongs to a cycle for which
// no safe descent was found. Only a true entry can grow the stack.
type recursionPlan map[*ir.Func]bool

// recursiveEntries proves a single decreasing measure for each recursive
// component. Require all its entries to check the same argument type. A
// conversion on a cycle edge could wrap and invalidate the descent proof.
func recursiveEntries(funcs []*ir.Func) recursionPlan {
	var guarded recursionPlan
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if !recursive {
			return
		}
		if guarded == nil {
			guarded = make(recursionPlan)
		}
		for _, fn := range group {
			guarded[fn] = false
		}
		if group[0].Type().NumParams() == 0 {
			return
		}
		measure := group[0].Type().Param(0).Type
		if !measure.IsInteger() {
			return
		}
		members := make(map[*ir.Func]bool, len(group))
		for _, fn := range group {
			if fn.Type().NumParams() == 0 || fn.Type().Param(0).Type != measure {
				return
			}
			members[fn] = true
		}
		for _, fn := range group {
			if !descendingRecursion(fn, members) {
				return
			}
		}
		for fn := range members {
			guarded[fn] = true
		}
	})
	return guarded
}

// Every call into the group decreases a positive argument by one.
// Preserve the actual calls and the cleanup of each activation.
func descendingRecursion(fn *ir.Func, members map[*ir.Func]bool) bool {
	if !concreteBody(fn) || len(fn.Body) < 2 {
		return false
	}
	p, ok := fn.Type().Param(0).Nname.(*ir.Name)
	if !ok || p == nil {
		return false
	}
	first, ok := fn.Body[0].(*ir.IfStmt)
	if !ok || len(first.Init()) != 0 || len(first.Body) != 1 || len(first.Else) != 0 {
		return false
	}
	if op := first.Body[0].Op(); op != ir.ORETURN && op != ir.OPANIC {
		return false
	}
	test, ok := first.Cond.(*ir.BinaryExpr)
	if !ok || test.X != p || len(test.Init()) != 0 || !integerLiteral(test.Y, 0) ||
		test.Op() != ir.OLE && (test.Op() != ir.OEQ || p.Type().IsSigned()) {
		return false
	}
	if ir.Any(first, func(n ir.Node) bool { return members[directTarget(n)] }) {
		return false
	}
	seen := false
	for _, stmt := range fn.Body[1:] {
		if ir.Any(stmt, func(n ir.Node) bool {
			if !members[directTarget(n)] {
				return false
			}
			call := n.(*ir.CallExpr)
			if len(call.Args) == 0 || len(call.Init()) != 0 || call.GoDefer {
				return true
			}
			step, ok := call.Args[0].(*ir.BinaryExpr)
			seen = true
			return !ok || step.Op() != ir.OSUB || len(step.Init()) != 0 || step.X != p || !integerLiteral(step.Y, 1)
		}) {
			return false
		}
	}
	return seen && !ir.Reassigned(p)
}

// Run after ownership lowering so neither cleanup insertion nor an early
// return can precede the check. The linker measures one activation with
// recursive edges cut and requires the check before any recursive call.
func guardRecursion(fn *ir.Func) {
	ir.WithFunc(fn, func() {
		check := typecheck.Call(fn.Pos(), typecheck.LookupRuntime("ownershipStackCheck"), nil, false)
		fn.Body = append(ir.Nodes{check}, fn.Body...)
	})
	fn.Pragma |= ir.Noinline
}
