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

// A launch record is written exactly once. A single private call in
// main can share its frame after copying scalar arguments. A deadlock
// can then resume the suspended exchange just to unwind that frame.
func lowerLauncher(pkg *ir.Package) {
	if base.Ctxt.Pkgpath != "main" {
		return
	}
	for _, main := range pkg.Funcs {
		if main.Sym().Name != "main" || !concreteBody(main) || !entryFrame(main) {
			continue
		}
		// No edge may re-enter the launch site. Keep direct launches and
		// closure environments in their original frame.
		if len(main.Body) > 1 {
			for _, s := range main.Body {
				if ir.Any(s, func(n ir.Node) bool {
					switch n.Op() {
					case ir.OGOTO, ir.OLABEL, ir.ODEFER, ir.OCLOSURE, ir.OGO:
						return true
					}
					return false
				}) {
					return
				}
			}
		}
		for i, s := range main.Body {
			call, use := launcherCall(s)
			if call == nil || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.GoDefer || call.IsDDD {
				continue
			}
			fn := directTarget(call)
			if fn == nil || fn == main || !concreteBody(fn) || fn.Sym().Pkg != types.LocalPkg ||
				fn.Pragma != 0 || fn.Sym().Linkname != "" || types.IsExported(fn.Sym().Name) ||
				fn.Type().NumResults() > 1 || !launchArguments(fn, call) || !slices.Contains(pkg.Funcs, fn) {
				continue
			}
			if !ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGO }) {
				continue
			}
			if singleLauncher(pkg, fn, call) {
				moveLauncher(pkg, main, fn, i, call, use)
			}
			return
		}
		return
	}
}

// Copy by value even when two parameters name the same caller local.
// The launch can reassign one copy without changing the other.
func launchArguments(fn *ir.Func, call *ir.CallExpr) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || len(call.Args) != sig.NumParams() {
		return false
	}
	for i, p := range sig.Params() {
		x, _ := p.Nname.(*ir.Name)
		if x == nil || ir.IsBlank(x) || x.Curfn != fn || x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() ||
			!types.Identical(call.Args[i].Type(), p.Type) || !localWord(call.Args[i]) {
			return false
		}
	}
	return true
}

func moveLauncher(pkg *ir.Package, main, fn *ir.Func, index int, call *ir.CallExpr, use *ir.Node) {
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
	for _, n := range body {
		if ir.Any(n, func(v ir.Node) bool {
			switch v.Op() {
			case ir.ORETURN, ir.ODEFER, ir.OCLOSURE, ir.OGOTO, ir.OLABEL:
				return true
			}
			return false
		}) {
			return
		}
	}
	var locals []*ir.Name
	for _, x := range fn.Dcl {
		if x.Class == ir.PPARAM {
			continue
		}
		if x.Class == ir.PPARAMOUT && result != nil && x == fn.Type().Result(0).Nname {
			continue
		}
		if x.Class != ir.PAUTO || x.IsClosureVar() || x.Curfn != fn || (result != nil || index+1 < len(main.Body)) && !scalar(x.Type()) && !x.Type().IsChan() {
			return
		}
		locals = append(locals, x)
	}
	for _, x := range locals {
		x.Curfn = main
	}
	main.Dcl = append(main.Dcl, locals...)
	if len(call.Args) != 0 {
		body, result = bindLaunchArguments(main, fn, call, body, result)
	}
	if use != nil {
		pos := result.Pos()
		tmp := typecheck.TempAt(pos, main, result.Type())
		save := ir.NewAssignStmt(pos, tmp, result)
		save.Def = true
		tmp.Defn = save
		save.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, tmp))
		body = append(body, typecheck.Stmt(save))
		*use = tmp
		body = append(body, main.Body[index])
	}
	main.Body = slices.Replace(main.Body, index, index+1, body...)
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(f *ir.Func) bool { return f == fn })
}

// Give each formal a fresh local, preserving assignments to a parameter
// even when the caller uses the same name after the launch.
func bindLaunchArguments(main, fn *ir.Func, call *ir.CallExpr, body ir.Nodes, result ir.Node) (ir.Nodes, ir.Node) {
	var prefix ir.Nodes
	copies := make(map[*ir.Name]*ir.Name)
	for i, arg := range call.Args {
		pos := arg.Pos()
		x := main.NewLocal(pos, typecheck.LookupNum(".launchArg", len(main.Dcl)), arg.Type())
		as := ir.NewAssignStmt(pos, x, arg)
		as.Def = true
		x.Defn = as
		as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
		prefix.Append(typecheck.Stmt(as))
		copies[fn.Type().Param(i).Nname.(*ir.Name)] = x
	}
	var bind func(ir.Node) ir.Node
	bind = func(n ir.Node) ir.Node {
		if x, ok := n.(*ir.Name); ok {
			if y := copies[x]; y != nil {
				return y
			}
			return n
		}
		ir.EditChildrenWithHidden(n, bind)
		return n
	}
	for i, n := range body {
		body[i] = bind(n)
	}
	if result != nil {
		result = bind(result)
	}
	return append(prefix, body...), result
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
	if as, ok := n.(*ir.AssignStmt); ok && as.Op() == ir.OAS {
		x, _ := as.X.(*ir.Name)
		if x == nil || x.Class != ir.PAUTO || x.Addrtaken() || !scalar(x.Type()) {
			return nil, nil
		}
		for _, init := range as.Init() {
			if d, ok := init.(*ir.Decl); !ok || d.X != x || len(d.Init()) != 0 {
				return nil, nil
			}
		}
		call, _ := as.Y.(*ir.CallExpr)
		return call, &as.Y
	}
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
