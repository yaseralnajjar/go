// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A record carrying an error may need two independent slots for its
// text and identity. Expose field transfers before splitting the record
// so a method sees exactly the same bindings as its caller.
func recordAccessMethod(fn *ir.Func) bool {
	t := fn.Type()
	if t.Recv() == nil || !recordReceiver(t.Recv().Type) || t.NumParams() != 0 || !supportedMethod(fn) ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	if t.NumResults() != 0 && (t.NumResults() != 1 || t.Result(0).Sym != nil || t.Result(0).Type != types.ErrorType) {
		return false
	}
	return slices.ContainsFunc(t.Recv().Type.Elem().Fields(), func(f *types.Field) bool { return f.Type == types.ErrorType })
}

// Check both the declaration and the private copy with an explicit
// receiver. Every input is a field, a local snapshot, nil or a package
// error (subject to the ordinary sentinel checks after expansion).
func recordAccessBody(fn *ir.Func) bool {
	if !concreteDeclaration(fn) || len(fn.Type().RecvParams()) != 1 {
		return false
	}
	recv := fn.Type().RecvParams()[0]
	if recv.Nname == nil || !recordReceiver(recv.Type) {
		return false
	}
	fields := recv.Type.Elem().Fields()
	field := func(n ir.Node) bool {
		s, ok := n.(*ir.SelectorExpr)
		return ok && s.Op() == ir.ODOTPTR && s.X == recv.Nname && len(s.Init()) == 0 && s.Prealloc == nil && s.Type() == types.ErrorType &&
			s.Selection != nil && s.Selection.Type == s.Type() && slices.Contains(fields, s.Selection)
	}
	var locals ir.NameSet
	value := func(n ir.Node) bool {
		if n == nil || n.Type() != types.ErrorType || len(n.Init()) != 0 {
			return false
		}
		if x, ok := n.(*ir.Name); ok {
			return x.Class == ir.PEXTERN || locals.Has(x)
		}
		return ir.IsNil(n) || field(n)
	}
	used := false
	for i, stmt := range fn.Body {
		switch n := stmt.(type) {
		case *ir.AssignStmt:
			if !value(n.Y) {
				return false
			}
			used = used || field(n.Y)
			if n.Def {
				x := recordLocal(fn, n)
				if x == nil || x.Defn != n || !recordDecl(n, x) || x.Type() != types.ErrorType {
					return false
				}
				locals.Add(x)
			} else if len(n.Init()) == 0 && field(n.X) {
				used = true
			} else {
				return false
			}
		case *ir.ReturnStmt:
			if i != len(fn.Body)-1 || len(n.Init()) != 0 || len(n.Results) != fn.Type().NumResults() {
				return false
			}
			if len(n.Results) == 0 {
				return used
			}
			return value(n.Results[0]) && (used || field(n.Results[0]))
		default:
			return false
		}
	}
	return used && fn.Type().NumResults() == 0
}

func lowerRecordAccesses(pkg *ir.Package) {
	methods := make(map[*ir.Func]bool)
	// Library callers can still refer to the original method. Imported
	// callers use a private copy with the receiver as its first argument.
	// Require the same field-only body in either calling convention.
	for _, fn := range pkg.Funcs {
		original := pkg.OwnershipMethodOrigins[fn]
		if original == nil {
			if !recordAccessMethod(fn) || !recordAccessBody(fn) {
				continue
			}
		} else {
			if !recordAccessMethod(original) {
				continue
			}
			if !recordAccessBody(fn) {
				reject(fn, "invalid record field transfer template")
				return
			}
		}
		methods[fn] = true
		markTemplate(pkg, fn)
	}
	if len(methods) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		if methods[fn] || !concreteDeclaration(fn) {
			continue
		}
		ir.WithFunc(fn, func() {
			var addressed ir.NameSet
			expand := func(stmt ir.Node) ir.Nodes {
				expr := stmt
				switch n := stmt.(type) {
				case *ir.AssignStmt:
					dst, ok := n.X.(*ir.Name)
					if !ok || len(n.Init()) != 0 && !recordDecl(n, dst) {
						return nil
					}
					expr = n.Y
				case *ir.ReturnStmt:
					if len(n.Results) != 1 || len(n.Init()) != 0 {
						return nil
					}
					expr = n.Results[0]
				}
				call, ok := expr.(*ir.CallExpr)
				if !ok {
					return nil
				}
				target := errorTarget(call)
				if !methods[target] {
					return nil
				}
				return expandRecordAccess(fn, target, stmt, call, &addressed)
			}
			rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
				if branch, ok := stmt.(*ir.IfStmt); ok && len(branch.Init()) == 1 {
					if init := expand(branch.Init()[0]); len(init) > 0 {
						branch.SetInit(nil)
						return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(branch.Pos(), append(init, branch)))}
					}
				}
				return expand(stmt)
			})
			checkRecordAddresses(fn, addressed)
		})
	}
}

func expandRecordAccess(fn, target *ir.Func, stmt ir.Node, call *ir.CallExpr, addressed *ir.NameSet) ir.Nodes {
	if len(call.Init()) != 0 || len(call.Args) != 1 || call.GoDefer || call.IsDDD || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 {
		return nil
	}
	recv := target.Type().RecvParams()[0].Type
	arg := call.Args[0]
	if !types.Identical(arg.Type(), recv) {
		return nil
	}
	if addr, ok := arg.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR && len(addr.Init()) == 0 {
		arg = addr.X
	}
	x, ok := arg.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO || x.AutoTemp() || x.IsClosureVar() {
		return nil
	}
	if x.Type().IsPtr() {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || as.X != x || !as.Def || !recordAllocation(fn, as.Y) || ir.Reassigned(x) {
			return nil
		}
	} else {
		addressed.Add(x)
	}
	pos := call.Pos()
	fields := recv.Elem().Fields()
	locals := make(map[*ir.Name]*ir.Name)
	project := func(n ir.Node) ir.Node {
		if s, ok := n.(*ir.SelectorExpr); ok {
			return typecheck.DotField(pos, x, slices.Index(fields, s.Selection))
		}
		if v, ok := n.(*ir.Name); ok && locals[v] != nil {
			return locals[v]
		}
		return n
	}
	var body ir.Nodes
	for _, op := range target.Body {
		switch n := op.(type) {
		case *ir.AssignStmt:
			if n.Def {
				as := ir.NewAssignStmt(pos, nil, project(n.Y))
				locals[n.X.(*ir.Name)] = bindOwnerSlot(fn, as, types.ErrorType)
				body.Append(typecheck.Stmt(as))
			} else {
				body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, project(n.X), project(n.Y))))
			}
		case *ir.ReturnStmt:
			if len(n.Results) != 0 {
				v := project(n.Results[0])
				switch dst := stmt.(type) {
				case *ir.AssignStmt:
					dst.Y = v
				case *ir.ReturnStmt:
					dst.Results[0] = v
				case *ir.CallExpr:
					stmt = typecheck.Stmt(ir.NewAssignStmt(pos, ir.BlankNode, v))
				}
				body.Append(stmt)
			}
		}
	}
	return body
}

// An implicit &x used only by the expanded calls no longer takes the
// address of x. Recheck the remaining body, including hidden operands,
// before making the local eligible for field splitting.
func checkRecordAddresses(fn *ir.Func, candidates ir.NameSet) {
	if len(candidates) == 0 {
		return
	}
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		if n.Op() == ir.OCLOSURE {
			return true
		}
		if a, ok := n.(*ir.AddrExpr); ok && a.Op() == ir.OADDR {
			if x, ok := ir.OuterValue(a.X).(*ir.Name); ok {
				delete(candidates, x)
			}
		}
		return ir.DoChildrenWithHidden(n, check)
	}
	if !check(fn) {
		for x := range candidates {
			x.SetAddrtaken(false)
		}
	}
}
