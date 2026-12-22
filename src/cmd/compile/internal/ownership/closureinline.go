// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// InlineClosureCalls uses the checked body of a lifted closure, after
// the borrow, drop and escape checks. Only scalar updates followed by
// one integer result qualify. Keep the initialization on the expression
// itself so short-circuiting skips both the updates and the result.
func InlineClosureCalls(pkg *ir.Package) {
	for _, fn := range pkg.Funcs {
		calls := pkg.OwnershipClosureCalls[fn]
		if len(calls) == 0 {
			continue
		}
		ir.WithFunc(fn, func() {
			rewrite := func(slot *ir.Node) {
				if call, ok := (*slot).(*ir.CallExpr); ok && calls[call] != nil {
					if expr := inlineClosureCall(fn, call, calls[call]); expr != nil {
						*slot = expr
					}
				}
			}
			// Only replace expressions, never a discarded, deferred or
			// standalone call in a statement list or initializer.
			ir.VisitList(fn.Body, func(n ir.Node) {
				switch v := n.(type) {
				case *ir.BinaryExpr:
					rewrite(&v.X)
					rewrite(&v.Y)
				case *ir.ReturnStmt:
					for i := range v.Results {
						rewrite(&v.Results[i])
					}
				case *ir.AssignStmt:
					rewrite(&v.Y)
				}
			})
		})
	}
}

func inlineClosureCall(caller *ir.Func, call *ir.CallExpr, fn *ir.Func) ir.Node {
	if directTarget(call) != fn || !concreteBody(fn) || len(fn.Body) > 4 ||
		len(call.Init()) != 0 || !synchronousCallback(call, nil) || call.NoInline || SourcePragmas(fn)&ir.Noinline != 0 ||
		fn.Type().NumResults() != 1 || call.Type() != fn.Type().Result(0).Type || !call.Type().IsInteger() {
		return nil
	}
	ret, ok := fn.Body[len(fn.Body)-1].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}

	// A value argument must keep its entry value through all stores.
	// Pointer arguments may only appear under a scalar dereference.
	args := make(closureOperands, len(call.Args))
	for i, arg := range call.Args {
		f := fn.Type().Param(i)
		p, _ := f.Nname.(*ir.Name)
		if p == nil || p.Curfn != fn || p.Class != ir.PPARAM || p.Addrtaken() || !types.Identical(f.Type, arg.Type()) || len(arg.Init()) != 0 {
			return nil
		}
		switch a := arg.(type) {
		case *ir.BasicLit:
		case *ir.Name:
			if a.Curfn != caller || !stableInput(a) {
				return nil
			}
		case *ir.AddrExpr:
			x, ok := a.X.(*ir.Name)
			if !ok || a.Op() != ir.OADDR || x.Curfn != caller || x.Class != ir.PAUTO || x.IsClosureVar() || x.Esc() == ir.EscHeap || !x.Type().IsInteger() {
				return nil
			}
		default:
			return nil
		}
		args[p] = arg
	}

	var init ir.Nodes
	for _, stmt := range fn.Body[:len(fn.Body)-1] {
		as, ok := stmt.(*ir.AssignOpStmt)
		if !ok || len(as.Init()) != 0 || !nonTrappingArithmetic(as.AsOp) || as.X.Op() != ir.ODEREF || !as.X.Type().IsInteger() {
			return nil
		}
		dst, src := args.value(as.X), args.value(as.Y)
		if dst == nil || src == nil {
			return nil
		}
		update := ir.Copy(as).(*ir.AssignOpStmt)
		update.X, update.Y = dst, src
		update.SetPos(call.Pos())
		init.Append(update)
	}
	result := args.value(ret.Results[0])
	if result == nil {
		return nil
	}
	// Snapshot before another call in the same expression can update
	// the same environment. The result has no pointers or cleanup.
	tmp := typecheck.TempAt(call.Pos(), caller, call.Type())
	init.Append(typecheck.Stmt(ir.NewAssignStmt(call.Pos(), tmp, result)))
	return ir.InitExpr(init, tmp)
}

type closureOperands map[*ir.Name]ir.Node

func (args closureOperands) value(n ir.Node) ir.Node {
	if len(n.Init()) != 0 || !n.Type().IsInteger() {
		return nil
	}
	switch v := n.(type) {
	case *ir.BasicLit:
		return v
	case *ir.Name:
		return args[v]
	case *ir.StarExpr:
		p, _ := v.X.(*ir.Name)
		if args[p] == nil {
			return nil
		}
		if addr, ok := args[p].(*ir.AddrExpr); ok {
			return addr.X
		}
		read := ir.Copy(v).(*ir.StarExpr)
		read.X = args[p]
		return read
	case *ir.UnaryExpr:
		p, _ := v.X.(*ir.Name)
		if v.Op() != ir.OLEN || args[p] == nil || !p.Type().IsString() {
			return nil
		}
		length := ir.Copy(v).(*ir.UnaryExpr)
		length.X = args[p]
		return length
	case *ir.BinaryExpr:
		if !nonTrappingArithmetic(v.Op()) || v.RType != nil {
			return nil
		}
		x, y := args.value(v.X), args.value(v.Y)
		if x == nil || y == nil {
			return nil
		}
		op := ir.Copy(v).(*ir.BinaryExpr)
		op.X, op.Y = x, y
		return op
	}
	return nil
}
