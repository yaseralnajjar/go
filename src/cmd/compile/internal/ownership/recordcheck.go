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

// Each path may update several records and return different results.
// After expansion the ordinary flow checks decide which error
// identities and guards reach the caller.
type recordVerifier struct {
	fn          *ir.Func
	roots       ir.NameSet
	buffers     ir.NameSet
	locals      ir.NameSet
	specialized bool
}

func recordAccessBody(fn *ir.Func) bool {
	if !concreteDeclaration(fn) {
		return false
	}
	v := recordVerifier{fn: fn}
	for _, p := range fn.Type().RecvParams() {
		x, ok := p.Nname.(*ir.Name)
		if !ok || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() || x.Type() != p.Type {
			return false
		}
		switch {
		case recordReceiver(p.Type):
			v.roots.Add(x)
		case view(p.Type):
			// The caller retains the backing store. Only buffer reads
			// and synchronous method arguments may use this header.
			v.buffers.Add(x)
		case scalar(p.Type) || p.Type == types.ErrorType:
			v.locals.Add(x)
		default:
			return false
		}
	}
	for _, f := range fn.Type().Results() {
		if f.Sym == nil {
			continue
		}
		x, ok := f.Nname.(*ir.Name)
		if !ok || f.Sym.IsBlank() || x.Class != ir.PPARAMOUT || x.Curfn != fn || x.Type() != f.Type ||
			x.Addrtaken() || x.IsClosureVar() || !scalar(f.Type) && f.Type != types.ErrorType {
			return false
		}
		v.locals.Add(x)
	}
	return v.block(fn.Body, true) && (v.specialized || recordQuery(fn) != nil)
}

func (v *recordVerifier) boundField(n ir.Node) bool {
	s, ok := n.(*ir.SelectorExpr)
	if !ok || s.Op() != ir.ODOTPTR || len(s.Init()) != 0 || s.Prealloc != nil ||
		s.Selection == nil || s.Selection.Type != s.Type() || len(s.X.Init()) != 0 {
		return false
	}
	x, ok := s.X.(*ir.Name)
	return ok && v.roots.Has(x) && slices.Contains(x.Type().Elem().Fields(), s.Selection)
}

func (v *recordVerifier) field(s ir.Node) bool {
	if !v.boundField(s) {
		return false
	}
	if s.Type() == types.ErrorType {
		v.specialized = true
		return true
	}
	return scalar(s.Type())
}

// Inputs, named outputs and local definitions all have private
// bindings in the expansion. A bound record field is the only other
// location a transfer may update.
func (v *recordVerifier) destination(n ir.Node) bool {
	if x, ok := n.(*ir.Name); ok {
		return len(x.Init()) == 0 && v.locals.Has(x)
	}
	return v.field(n)
}

func (v *recordVerifier) value(n ir.Node, t *types.Type) bool {
	if n == nil || len(n.Init()) != 0 || !types.Identical(n.Type(), t) || !scalar(t) && t != types.ErrorType {
		return false
	}
	if x, ok := n.(*ir.Name); ok {
		return v.locals.Has(x) || t == types.ErrorType && x.Class == ir.PEXTERN
	}
	if e, ok := n.(*ir.UnaryExpr); ok {
		return (e.Op() == ir.OLEN || e.Op() == ir.OCAP) && t == types.Types[types.TINT] && v.buffer(e.X)
	}
	if e, ok := n.(*ir.BinaryExpr); ok {
		return t.IsInteger() && e.RType == nil && nonTrappingArithmetic(e.Op()) && v.value(e.X, t) && v.value(e.Y, t)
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
		case *ir.ForStmt:
			// A loop may only fall through or take its own back edge.
			// The return join does not route exits out of a loop.
			if n.Label != nil || len(n.Init()) != 0 || n.Post != nil || n.Cond == nil || !v.condition(n.Cond) ||
				ir.Any(n, func(x ir.Node) bool { return x.Op() == ir.ORETURN }) || !v.block(n.Body, false) {
				return false
			}
		case *ir.BinaryExpr:
			if !v.copyBuffer(n) {
				return false
			}
		case *ir.AssignOpStmt:
			if len(n.Init()) != 0 || !nonTrappingArithmetic(n.AsOp) ||
				!n.X.Type().IsInteger() || !v.destination(n.X) || !v.value(n.Y, n.X.Type()) {
				return false
			}
		case *ir.AssignStmt:
			if !v.assign(n) {
				return false
			}
		case *ir.AssignListStmt:
			if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) || n.Def && (len(n.Init()) != len(n.Lhs) || !declaredBindings(v.fn, n, assignmentName)) || !n.Def && len(n.Init()) != 0 {
				return false
			}
			dispatch := v.dispatch(n.Rhs)
			for i, rhs := range n.Rhs {
				if !types.Identical(rhs.Type(), n.Lhs[i].Type()) || !dispatch && !v.value(rhs, n.Lhs[i].Type()) || !n.Def && !v.destination(n.Lhs[i]) {
					return false
				}
			}
			if n.Def {
				for _, x := range n.Lhs {
					v.locals.Add(x.(*ir.Name))
				}
			}
		case *ir.CallExpr:
			if !v.dispatchCall(n) {
				return false
			}
		case *ir.ReturnStmt:
			results := recordReturnValues(v.fn, n)
			if i != len(body)-1 || len(n.Init()) != 0 || len(results) != v.fn.Type().NumResults() {
				return false
			}
			dispatch := v.dispatch(results)
			for i, result := range results {
				t := v.fn.Type().Result(i).Type
				if !types.Identical(result.Type(), t) || !dispatch && !v.value(result, t) {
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

func (v *recordVerifier) assign(n *ir.AssignStmt) bool {
	if n.Y == nil {
		x := recordLocal(v.fn, n)
		if x == nil || n.Def || x.Defn != nil || !recordDecl(n, x) || !scalar(x.Type()) && x.Type() != types.ErrorType {
			return false
		}
		v.locals.Add(x)
		return true
	}
	if ir.IsBlank(n.X) {
		if n.Def || len(n.Init()) != 0 || !v.value(n.Y, n.Y.Type()) && !v.copyBuffer(n.Y) {
			return false
		}
		return true
	}
	if !types.Identical(n.X.Type(), n.Y.Type()) {
		return false
	}
	if x, ok := n.X.(*ir.Name); ok && v.buffers.Has(x) {
		// Re-slicing changes the private parameter header only.
		s, ok := n.Y.(*ir.SliceExpr)
		if n.Def || len(n.Init()) != 0 || !ok || s.X != x || !v.buffer(s) {
			return false
		}
		return true
	}
	if !v.value(n.Y, n.X.Type()) && !v.copyBuffer(n.Y) && !v.dispatch(ir.Nodes{n.Y}) {
		return false
	}
	if n.Def {
		x := recordLocal(v.fn, n)
		if x == nil || x.Defn != n || !recordDecl(n, x) {
			return false
		}
		v.locals.Add(x)
	} else if len(n.Init()) != 0 || !v.destination(n.X) {
		return false
	}
	return true
}
