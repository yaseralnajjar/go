// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Substitute small, pure scalar predicates from checked shape bodies.
// A helper may delegate comparisons to another instantiation, but the
// dictionary may only select a previously verified subdictionary. Never
// reload a body, speculate a call or move a load across a condition.
func inlineScalarCondition(fn *ir.Func, slot *ir.Node) {
	switch n := (*slot).(type) {
	case *ir.LogicalExpr:
		inlineScalarCondition(fn, &n.X)
		inlineScalarCondition(fn, &n.Y)
	case *ir.UnaryExpr:
		if n.Op() == ir.ONOT {
			inlineScalarCondition(fn, &n.X)
		}
	case *ir.CallExpr:
		target := directTarget(n)
		if target == nil || !shapeBody(target) {
			return
		}
		budget := 24
		expr := scalarPredicate(fn, n, nil, &budget)
		if expr == nil {
			return
		}

		// Snapshot every actual once in source order, even if the predicate
		// short circuits or uses one parameter several times.
		var init ir.Nodes
		args := make(map[*ir.Name]ir.Node)
		for i, arg := range n.Args[1:] {
			p := target.Type().Param(i + 1).Nname.(*ir.Name)
			tmp := typecheck.TempAt(n.Pos(), fn, p.Type())
			init.Append(typecheck.Stmt(ir.NewAssignStmt(n.Pos(), tmp, arg)))
			args[p] = tmp
		}
		var replace func(ir.Node) ir.Node
		replace = func(x ir.Node) ir.Node {
			if p, ok := x.(*ir.Name); ok {
				return args[p]
			}
			ir.EditChildren(x, replace)
			return x
		}
		*slot = ir.InitExpr(init, replace(expr))
	}
}

// A top-level argument can read an already bounded scalar, with no
// operation that could require a separate cleanup edge.
func scalarInput(fn *ir.Func, n ir.Node) bool {
	return !ir.Any(n, func(x ir.Node) bool {
		if len(x.Init()) != 0 {
			return true
		}
		switch x := x.(type) {
		case *ir.Name:
			return x.Curfn != fn || x.IsClosureVar() || x.Class != ir.PAUTO && x.Class != ir.PPARAM
		case *ir.BasicLit:
			return false
		case *ir.IndexExpr:
			return x.Op() != ir.OINDEX || x.Assigned || x.RType != nil || !x.Bounded() || !x.X.Type().IsSlice() || !scalar(x.Type())
		case *ir.BinaryExpr:
			return x.Op() != ir.OADD && x.Op() != ir.OSUB || !x.Type().IsInteger()
		}
		return true
	})
}

// Bind nested formals directly to the outer parameters. The expression
// tree is fresh, with only parameter and literal leaves shared. A failed
// proof leaves both the original call and the caller's locals untouched.
func scalarPredicate(caller *ir.Func, call *ir.CallExpr, outer map[*ir.Name]ir.Node, budget *int) ir.Node {
	fn := directTarget(call)
	if fn == nil || !shapeBody(fn) || len(fn.Body) != 1 || fn.Type().NumResults() != 1 ||
		!call.Type().IsBoolean() || fn.Type().Result(0).Type != call.Type() ||
		fn.Pragma&ir.Noinline != 0 || call.NoInline || !synchronousCallback(call, nil) ||
		len(call.Init()) != 0 || len(call.Fun.Init()) != 0 || len(call.Args) != fn.Type().NumParams() ||
		len(call.Args) < 2 || len(call.Args) > 5 || !(&checker{fn: caller}).dictionaryArg(call, fn, call.Args[0]) {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	args := make(map[*ir.Name]ir.Node)
	for i, a := range call.Args[1:] {
		p, _ := fn.Type().Param(i + 1).Nname.(*ir.Name)
		if p == nil || p.Curfn != fn || p.Class != ir.PPARAM || p.Addrtaken() || !scalar(p.Type()) || !types.Identical(p.Type(), a.Type()) || len(a.Init()) != 0 {
			return nil
		}
		if outer == nil {
			if !scalarInput(caller, a) {
				return nil
			}
			args[p] = p
		} else {
			x, _ := a.(*ir.Name)
			if outer[x] == nil {
				return nil
			}
			args[p] = outer[x]
		}
	}

	var copyExpr func(ir.Node) ir.Node
	copyExpr = func(n ir.Node) ir.Node {
		if *budget <= 0 || len(n.Init()) != 0 || !scalar(n.Type()) {
			return nil
		}
		*budget--
		switch x := n.(type) {
		case *ir.Name:
			return args[x]
		case *ir.BasicLit:
			return x
		case *ir.CallExpr:
			return scalarPredicate(fn, x, args, budget)
		case *ir.LogicalExpr:
			r := ir.Copy(x).(*ir.LogicalExpr)
			r.X, r.Y = copyExpr(x.X), copyExpr(x.Y)
			if r.X != nil && r.Y != nil {
				return r
			}
		case *ir.UnaryExpr:
			if x.Op() == ir.ONOT {
				r := ir.Copy(x).(*ir.UnaryExpr)
				r.X = copyExpr(x.X)
				if r.X != nil {
					return r
				}
			}
		case *ir.BinaryExpr:
			if x.RType != nil {
				return nil
			}
			switch x.Op() {
			case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
				r := ir.Copy(x).(*ir.BinaryExpr)
				r.X, r.Y = copyExpr(x.X), copyExpr(x.Y)
				if r.X != nil && r.Y != nil {
					return r
				}
			}
		}
		return nil
	}
	return copyExpr(ret.Results[0])
}
