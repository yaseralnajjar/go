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
	if use != nil {
		if fn.Type().NumResults() != 1 || fn.Type().Result(0).Sym != nil || !scalar(call.Type()) ||
			launchTail(body, call.Type(), nil) == nil {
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
			case ir.ORETURN:
				return use == nil
			case ir.ODEFER, ir.OCLOSURE, ir.OGOTO, ir.OLABEL:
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
		if x.Class == ir.PPARAMOUT && use != nil && x == fn.Type().Result(0).Nname {
			continue
		}
		if x.Class != ir.PAUTO || x.IsClosureVar() || x.Curfn != fn || (use != nil || index+1 < len(main.Body)) && !scalar(x.Type()) && !x.Type().IsChan() {
			return
		}
		locals = append(locals, x)
	}
	for _, x := range locals {
		x.Curfn = main
	}
	main.Dcl = append(main.Dcl, locals...)
	if use != nil {
		pos := call.Pos()
		tmp := main.NewLocal(pos, typecheck.LookupNum(".launchResult", len(main.Dcl)), call.Type())
		body = launchTail(body, call.Type(), tmp)
		if body == nil {
			base.FatalfAt(pos, "ownership: launch exits changed during lowering")
		}
		*use = tmp
		decl := ir.NewAssignStmt(pos, tmp, nil)
		decl.Def = true
		tmp.Defn = decl
		decl.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, tmp))
		body = append(ir.Nodes{typecheck.Stmt(decl)}, body...)
	}
	if len(call.Args) != 0 {
		body = bindFrameArguments(main, fn, call, body)
	}
	if use != nil {
		body = append(body, main.Body[index])
	}
	main.Body = slices.Replace(main.Body, index, index+1, body...)
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(f *ir.Func) bool { return f == fn })
}

// Give each value parameter a fresh local. A verified immutable channel
// parameter denotes the same handle throughout the synchronous call.
func bindFrameArguments(caller, fn *ir.Func, call *ir.CallExpr, body ir.Nodes) ir.Nodes {
	return bindFrame(caller, fn, call, body, make(map[*ir.Name]*ir.Name))
}

func bindFrame(caller, fn *ir.Func, call *ir.CallExpr, body ir.Nodes, copies map[*ir.Name]*ir.Name) ir.Nodes {
	var prefix ir.Nodes
	for i, arg := range call.Args {
		if copies[fn.Type().Param(i).Nname.(*ir.Name)] != nil {
			continue
		}
		if arg.Type().IsChan() {
			copies[fn.Type().Param(i).Nname.(*ir.Name)] = workerChannel(arg)
			continue
		}
		pos := arg.Pos()
		x := caller.NewLocal(pos, typecheck.LookupNum(".launchArg", len(caller.Dcl)), arg.Type())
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
	return append(prefix, body...)
}

// launchTail checks that every exit saves a scalar and reaches the
// caller's continuation. With dst == nil the tree is left intact.
// Visit guards backwards so each remaining suffix becomes exactly one
// else arm. Clip the prefix before appending the continuation to avoid
// overwriting that arm.
func launchTail(body ir.Nodes, typ *types.Type, dst *ir.Name) ir.Nodes {
	if len(body) == 0 {
		return nil
	}
	i := len(body) - 1
	switch last := body[i].(type) {
	case *ir.ReturnStmt:
		value := singleReturn(last)
		if value == nil || !types.Identical(value.Type(), typ) || !launchResult(value) {
			return nil
		}
		if dst != nil {
			body[i] = typecheck.Stmt(ir.NewAssignStmt(last.Pos(), dst, value))
		}
	case *ir.BlockStmt:
		// The reader preserves explicit blocks, including an else block.
		if len(last.Init()) != 0 {
			return nil
		}
		inner := launchTail(last.List, typ, dst)
		if inner == nil {
			return nil
		}
		if dst != nil {
			last.List = inner
		}
	case *ir.IfStmt:
		if len(last.Init()) != 0 || !launchResult(last.Cond) {
			return nil
		}
		left := launchTail(last.Body, typ, dst)
		right := launchTail(last.Else, typ, dst)
		if left == nil || right == nil {
			return nil
		}
		if dst != nil {
			last.Body, last.Else = left, right
		}
	default:
		return nil
	}
	for i--; i >= 0; i-- {
		if test, ok := body[i].(*ir.IfStmt); ok && exitsOnTrue(test) {
			if !launchResult(test.Cond) {
				return nil
			}
			left := launchTail(test.Body, typ, dst)
			if left == nil {
				return nil
			}
			if dst != nil {
				test.Body, test.Else = left, body[i+1:]
				body = body[: i+1 : i+1]
			}
			continue
		}
		if ir.Any(body[i], func(n ir.Node) bool { return n.Op() == ir.ORETURN }) {
			return nil
		}
	}
	return body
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
	case ir.OLEN, ir.OCAP:
		return textTable(n.(*ir.UnaryExpr).X)
	case ir.ORECV:
		ch := n.(*ir.UnaryExpr).X
		return scalar(n.Type()) && ch.Op() == ir.ONAME && len(ch.Init()) == 0
	case ir.ONOT, ir.ONEG, ir.OPLUS:
		return launchResult(n.(*ir.UnaryExpr).X)
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OOR, ir.OXOR:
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
		operand := &test.Cond
		for len((*operand).Init()) == 0 {
			switch v := (*operand).(type) {
			case *ir.CallExpr:
				return v, operand
			case *ir.LogicalExpr:
				operand = &v.X
			case *ir.UnaryExpr:
				if v.Op() != ir.ONOT {
					return nil, nil
				}
				operand = &v.X
			case *ir.BinaryExpr:
				switch v.Op() {
				case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
					operand = &v.X
				default:
					return nil, nil
				}
			default:
				return nil, nil
			}
		}
	}
	call, _ := n.(*ir.CallExpr)
	return call, nil
}

func singleLauncher(pkg *ir.Package, fn *ir.Func, call *ir.CallExpr) bool {
	return call.Fun == fn.Nname && functionReferences(pkg)[fn] == 1
}
