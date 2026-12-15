// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A launch record is written exactly once. For a private helper that
// constitutes the entire entry point, move its body into main before
// planning channels. This keeps just one launch frame, including when
// deadlock resumes a suspended exchange solely to unwind that frame.
func lowerLauncher(pkg *ir.Package) {
	if base.Ctxt.Pkgpath != "main" {
		return
	}
	for _, main := range pkg.Funcs {
		if main.Sym().Name != "main" || !concreteBody(main) || len(main.Body) != 1 || !entryFrame(main) {
			continue
		}
		call, use := launcherCall(main.Body[0])
		if call == nil || len(call.Init()) != 0 || len(call.Args) != 0 || call.GoDefer || call.IsDDD {
			return
		}
		fn := directTarget(call)
		if fn == nil || fn == main || !slices.Contains(pkg.Funcs, fn) || !concreteBody(fn) ||
			fn.Pragma != 0 || fn.Sym().Linkname != "" || types.IsExported(fn.Sym().Name) ||
			fn.Type().NumParams() != 0 || fn.Type().NumResults() > 1 || !singleLauncher(pkg, fn, call) {
			return
		}
		body := fn.Body
		var result ir.Node
		if ret, ok := body[len(body)-1].(*ir.ReturnStmt); ok && len(ret.Init()) == 0 && len(ret.Results) == 1 && use != nil {
			result = ret.Results[0]
			body = body[:len(body)-1]
		}
		if use != nil {
			if result == nil || fn.Type().NumResults() != 1 || fn.Type().Result(0).Sym != nil || !scalar(result.Type()) ||
				!types.Identical(call.Type(), result.Type()) || !launchResult(result) {
				return
			}
		} else if fn.Type().NumResults() != 0 {
			return
		}
		// Do not move a closure environment, parameter slot, deferred
		// call, or non-local exit into a different function. If main
		// continues, no local owner can survive into the continuation.
		spawns := false
		for _, n := range body {
			if ir.Any(n, func(v ir.Node) bool {
				switch v.Op() {
				case ir.OGO:
					spawns = true
				case ir.ORETURN, ir.ODEFER, ir.OCLOSURE, ir.OGOTO, ir.OLABEL:
					return true
				}
				return false
			}) {
				return
			}
		}
		if !spawns {
			return
		}
		var locals []*ir.Name
		for _, x := range fn.Dcl {
			if x.Class == ir.PPARAMOUT && result != nil && x == fn.Type().Result(0).Nname {
				continue
			}
			if x.Class != ir.PAUTO || x.IsClosureVar() || x.Curfn != fn || result != nil && !scalar(x.Type()) && !x.Type().IsChan() {
				return
			}
			locals = append(locals, x)
		}
		for _, x := range locals {
			x.Curfn = main
		}
		main.Dcl = append(main.Dcl, locals...)
		if use != nil {
			pos := result.Pos()
			tmp := typecheck.TempAt(pos, main, result.Type())
			save := ir.NewAssignStmt(pos, tmp, result)
			save.Def = true
			tmp.Defn = save
			save.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, tmp))
			body = append(body, typecheck.Stmt(save))
			*use = tmp
			body = append(body, main.Body[0])
		}
		main.Body = body
		pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(f *ir.Func) bool { return f == fn })
		return
	}
}

// Evaluate the return expression before entering the continuation.
// Keep channel operations in Go order, including short-circuit tests.
// Lowering and channel analysis subsequently check the saved expression.
func launchResult(n ir.Node) bool {
	if len(n.Init()) != 0 {
		return false
	}
	switch n.Op() {
	case ir.ONAME, ir.OLITERAL:
		return scalar(n.Type())
	case ir.ORECV:
		ch := n.(*ir.UnaryExpr).X
		return ch.Op() == ir.ONAME && len(ch.Init()) == 0
	case ir.OEQ, ir.ONE:
		test := n.(*ir.BinaryExpr)
		return launchResult(test.X) && launchResult(test.Y)
	case ir.OANDAND, ir.OOROR:
		test := n.(*ir.LogicalExpr)
		return launchResult(test.X) && launchResult(test.Y)
	}
	return false
}

// Only the unconditional first operand can execute the launch body.
// Its result is consumed immediately and cannot carry an owner.
func launcherCall(n ir.Node) (*ir.CallExpr, *ir.Node) {
	if test, ok := n.(*ir.IfStmt); ok && len(test.Init()) == 0 {
		if call, ok := test.Cond.(*ir.CallExpr); ok {
			return call, &test.Cond
		}
		if cmp, ok := test.Cond.(*ir.BinaryExpr); ok && len(cmp.Init()) == 0 && cmp.Y.Op() == ir.OLITERAL &&
			(cmp.Op() == ir.OEQ || cmp.Op() == ir.ONE) {
			call, _ := cmp.X.(*ir.CallExpr)
			return call, &cmp.X
		}
	}
	call, _ := n.(*ir.CallExpr)
	return call, nil
}

func singleLauncher(pkg *ir.Package, fn *ir.Func, call *ir.CallExpr) bool {
	uses := 0
	for _, caller := range pkg.Funcs {
		ir.VisitList(caller.Body, func(n ir.Node) {
			if n == fn.Nname {
				uses++
			}
		})
	}
	return call.Fun == fn.Nname && uses == 1
}
