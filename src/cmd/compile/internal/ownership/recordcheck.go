// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Each path may update the receiver and return different results.
// After expansion the ordinary flow checks decide which error
// identities and guards reach the caller.
type recordVerifier struct {
	fn        *ir.Func
	recv      *ir.Name
	locals    ir.NameSet
	usedError bool
}

func recordAccessBody(fn *ir.Func) bool {
	if !concreteDeclaration(fn) || len(fn.Type().RecvParams()) == 0 {
		return false
	}
	recv := fn.Type().RecvParams()[0]
	x, ok := recv.Nname.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PPARAM || !recordReceiver(recv.Type) {
		return false
	}
	v := recordVerifier{fn: fn, recv: x}
	for _, p := range fn.Type().RecvParams()[1:] {
		x, ok := p.Nname.(*ir.Name)
		if !ok || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() ||
			x.Type() != p.Type || !scalar(p.Type) && p.Type != types.ErrorType {
			return false
		}
		v.locals.Add(x)
	}
	return v.block(fn.Body, true) && v.usedError
}

func (v *recordVerifier) field(n ir.Node) bool {
	s, ok := n.(*ir.SelectorExpr)
	if !ok || s.Op() != ir.ODOTPTR || s.X != v.recv || len(s.Init()) != 0 || s.Prealloc != nil ||
		s.Selection == nil || s.Selection.Type != s.Type() || !slices.Contains(v.recv.Type().Elem().Fields(), s.Selection) {
		return false
	}
	if s.Type() == types.ErrorType {
		v.usedError = true
		return true
	}
	return scalar(s.Type())
}

func (v *recordVerifier) value(n ir.Node, t *types.Type) bool {
	if n == nil || len(n.Init()) != 0 || !types.Identical(n.Type(), t) || !scalar(t) && t != types.ErrorType {
		return false
	}
	if x, ok := n.(*ir.Name); ok {
		return v.locals.Has(x) || t == types.ErrorType && x.Class == ir.PEXTERN
	}
	return n.Op() == ir.OLITERAL || ir.IsNil(n) || v.field(n)
}

// Conditions observe only scalar or error values. In particular they
// cannot register new effects before a short-circuited operand.
func (v *recordVerifier) condition(n ir.Node) bool {
	if len(n.Init()) != 0 || !n.Type().IsBoolean() {
		return false
	}
	switch e := n.(type) {
	case *ir.LogicalExpr:
		return v.condition(e.X) && v.condition(e.Y)
	case *ir.UnaryExpr:
		return e.Op() == ir.ONOT && v.condition(e.X)
	case *ir.BinaryExpr:
		switch e.Op() {
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
			return e.RType == nil && v.value(e.X, e.X.Type()) && v.value(e.Y, e.X.Type())
		}
		return false
	}
	return v.value(n, n.Type())
}

func (v *recordVerifier) block(body ir.Nodes, outer bool) bool {
	if !outer && len(body) != 0 {
		// Branch locals cannot establish facts for a sibling.
		parent := v.locals
		v.locals = maps.Clone(parent)
		defer func() { v.locals = parent }()
	}
	for i, stmt := range body {
		switch n := stmt.(type) {
		case *ir.BlockStmt:
			if len(n.Init()) != 0 || !v.block(n.List, false) {
				return false
			}
		case *ir.IfStmt:
			if len(n.Init()) != 0 || !v.condition(n.Cond) || !v.block(n.Body, false) || !v.block(n.Else, false) {
				return false
			}
		case *ir.AssignOpStmt:
			if len(n.Init()) != 0 || !nonTrappingArithmetic(n.AsOp) ||
				!n.X.Type().IsInteger() || !v.field(n.X) || !v.value(n.Y, n.X.Type()) {
				return false
			}
		case *ir.AssignStmt:
			if !v.value(n.Y, n.X.Type()) {
				return false
			}
			if n.Def {
				x := recordLocal(v.fn, n)
				if x == nil || x.Defn != n || !recordDecl(n, x) {
					return false
				}
				v.locals.Add(x)
			} else if x, ok := n.X.(*ir.Name); ok {
				if len(n.Init()) != 0 || x.Class != ir.PAUTO || !v.locals.Has(x) {
					return false
				}
			} else if len(n.Init()) != 0 || !v.field(n.X) {
				return false
			}
		case *ir.AssignListStmt:
			if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) || n.Def && !freshDecls(v.fn, n) || !n.Def && len(n.Init()) != 0 {
				return false
			}
			for i, rhs := range n.Rhs {
				if !v.value(rhs, n.Lhs[i].Type()) || !n.Def && !v.field(n.Lhs[i]) {
					return false
				}
			}
			if n.Def {
				for _, x := range n.Lhs {
					v.locals.Add(x.(*ir.Name))
				}
			}
		case *ir.ReturnStmt:
			if i != len(body)-1 || len(n.Init()) != 0 || len(n.Results) != v.fn.Type().NumResults() {
				return false
			}
			for i, result := range n.Results {
				if !v.value(result, v.fn.Type().Result(i).Type) {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
	return !outer || v.fn.Type().NumResults() == 0 || recordReturns(body)
}
