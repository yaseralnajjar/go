// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// InlinePredicates substitutes a checked comparison at a branch in
// a specialized callback loop. The general inliner would reload the
// original unchecked body. Use only the verified IR and keep the call
// if the substitution could introduce effects or change evaluation order.
func InlinePredicates(pkg *ir.Package) {
	for _, fn := range pkg.Funcs {
		if !shapeBody(fn) {
			continue
		}
		ir.WithFunc(fn, func() {
			ir.VisitList(fn.Body, func(n ir.Node) {
				switch stmt := n.(type) {
				case *ir.IfStmt:
					inlineScalarCondition(fn, &stmt.Cond)
				case *ir.ForStmt:
					inlineScalarCondition(fn, &stmt.Cond)
				}
			})
		})
	}
	for fn := range pkg.OwnershipCallbackOrigins {
		ir.VisitList(fn.Body, func(n ir.Node) {
			stmt, ok := n.(*ir.IfStmt)
			if !ok {
				return
			}
			cond := &stmt.Cond
			if test, ok := stmt.Cond.(*ir.UnaryExpr); ok && test.Op() == ir.ONOT {
				cond = &test.X
			}
			if call, ok := (*cond).(*ir.CallExpr); ok {
				if cmp := predicateComparison(fn, call); cmp != nil {
					*cond = cmp
				}
			}
		})
	}
}

func predicateComparison(caller *ir.Func, call *ir.CallExpr) *ir.BinaryExpr {
	fn := directTarget(call)
	if fn == nil || !concreteBody(fn) || len(fn.Body) != 1 || fn.Type().NumResults() != 1 ||
		!call.Type().IsBoolean() || fn.Type().Result(0).Type != call.Type() ||
		SourcePragmas(fn)&ir.Noinline != 0 || call.NoInline || !synchronousCallback(call, nil) ||
		len(call.Init()) != 0 || len(call.Fun.Init()) != 0 || len(call.Args) != fn.Type().NumParams() {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	cmp, ok := ret.Results[0].(*ir.BinaryExpr)
	if !ok || cmp.RType != nil || len(cmp.Init()) != 0 || cmp.Type() != call.Type() || !wordScalar(cmp.X.Type()) || !wordScalar(cmp.Y.Type()) {
		return nil
	}
	switch cmp.Op() {
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
	default:
		return nil
	}
	// Even an unused actual must be a side-effect-free value. No
	// operators, hidden operands or reads of shared package state.
	args := make(map[*ir.Name]ir.Node, len(call.Args))
	for i, arg := range call.Args {
		f := fn.Type().Param(i)
		p, _ := f.Nname.(*ir.Name)
		if p == nil || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() || !types.Identical(f.Type, arg.Type()) || len(arg.Init()) != 0 ||
			!wordScalar(f.Type) && !view(f.Type) {
			return nil
		}
		if arg.Op() != ir.OLITERAL {
			x, ok := arg.(*ir.Name)
			if !ok || x.Curfn != caller || x.IsClosureVar() || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
				return nil
			}
		}
		args[p] = arg
	}
	x, y := predicateOperand(cmp.X, args), predicateOperand(cmp.Y, args)
	if x == nil || y == nil {
		return nil
	}
	result := ir.Copy(cmp).(*ir.BinaryExpr)
	result.X, result.Y = x, y
	result.SetPos(call.Pos())
	return result
}

func predicateOperand(n ir.Node, args map[*ir.Name]ir.Node) ir.Node {
	if len(n.Init()) != 0 {
		return nil
	}
	if n.Op() == ir.OLITERAL {
		return n
	}
	if x, ok := n.(*ir.Name); ok {
		return args[x]
	}
	// A search has already established the bound against this exact
	// capture and index. Do not speculate about any other projection.
	at, ok := n.(*ir.IndexExpr)
	if !ok || at.Op() != ir.OINDEX || at.Assigned || at.RType != nil || !at.Bounded() {
		return nil
	}
	data, _ := at.X.(*ir.Name)
	key, _ := at.Index.(*ir.Name)
	if args[data] == nil || args[key] == nil || !data.Type().IsSlice() || key.Type() != types.Types[types.TINT] {
		return nil
	}
	read := ir.Copy(at).(*ir.IndexExpr)
	read.X, read.Index = args[data], args[key]
	return read
}
