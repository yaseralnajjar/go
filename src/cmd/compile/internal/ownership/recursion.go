// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// descendingRecursion accepts direct calls that decrease a positive
// integer argument by one. Preserve the calls themselves, including
// allocation, evaluation order and the cleanup of each activation.
func descendingRecursion(fn *ir.Func) bool {
	if !concreteBody(fn) || len(fn.Body) < 2 || fn.Type().NumParams() == 0 {
		return false
	}
	p, ok := fn.Type().Param(0).Nname.(*ir.Name)
	if !ok || !p.Type().IsInteger() {
		return false
	}
	first, ok := fn.Body[0].(*ir.IfStmt)
	if !ok || len(first.Init()) != 0 || len(first.Body) != 1 || first.Body[0].Op() != ir.ORETURN || len(first.Else) != 0 {
		return false
	}
	test, ok := first.Cond.(*ir.BinaryExpr)
	if !ok || test.X != p || len(test.Init()) != 0 || !integerLiteral(test.Y, 0) ||
		test.Op() != ir.OLE && (test.Op() != ir.OEQ || p.Type().IsSigned()) {
		return false
	}
	if ir.Any(first, func(n ir.Node) bool { return directTarget(n) == fn }) {
		return false
	}
	seen := false
	for _, stmt := range fn.Body[1:] {
		if ir.Any(stmt, func(n ir.Node) bool {
			if directTarget(n) != fn {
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
