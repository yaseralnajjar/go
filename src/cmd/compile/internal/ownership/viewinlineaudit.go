// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// The reader builds a parameter assignment, fresh result variables and
// one exit label. Match the copy against the checked body, allowing only
// renaming of parameters and the expansion of returns into local stores
// followed by a jump to the common exit.
type viewInline struct {
	params  map[ir.Node]ir.Node
	results ir.Nodes
	exit    *types.Sym
	delay   bool
	views   []*ir.SliceExpr
}

func verifiedViewInline(caller *ir.Func, call *ir.CallExpr, inl *ir.InlinedCallExpr, locals []*ir.Name) bool {
	fn := directTarget(call)
	sig := fn.Type()
	init, body := inl.Init(), inl.Body
	if len(init) < 2 || len(body) != len(fn.Body)+1 || len(locals) != sig.NumParams()+sig.NumResults() ||
		len(inl.ReturnVars) != sig.NumResults() || inl.Type() != call.Type() || inl.Reshape != call.Reshape {
		return false
	}
	as, ok := init[0].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || !as.Def || len(as.Lhs) != sig.NumParams() || !slices.Equal(as.Rhs, call.Args) || !declaresInline(as.Init(), as.Lhs) {
		return false
	}
	label, ok := body[len(body)-1].(*ir.LabelStmt)
	if !ok || label.Label == nil || len(label.Init()) != 0 {
		return false
	}
	m := viewInline{
		params:  make(map[ir.Node]ir.Node),
		results: inl.ReturnVars,
		exit:    label.Label,
		delay:   fn.Inl.CanDelayResults,
	}
	seen := make(map[*ir.Name]bool, len(locals))
	for i, name := range locals {
		if name == nil || name.Class != ir.PAUTO || name.Curfn != caller || !name.InlFormal() || name.Addrtaken() || seen[name] {
			return false
		}
		seen[name] = true
		if i < sig.NumParams() {
			if name != as.Lhs[i] || !types.IdenticalStrict(name.Type(), sig.Param(i).Type) {
				return false
			}
			param, _ := sig.Param(i).Nname.(*ir.Name)
			if param == nil || param.Curfn != fn || param.Class != ir.PPARAM || m.params[param] != nil {
				return false
			}
			m.params[param] = name
		} else if j := i - sig.NumParams(); name != m.results[j] || !types.IdenticalStrict(name.Type(), sig.Result(j).Type) {
			return false
		}
	}
	init = init[1:]
	if !m.delay {
		for i, x := range m.results {
			if len(init) < 2 || !declaresInline(init[:1], m.results[i:i+1]) {
				return false
			}
			zero, ok := init[1].(*ir.AssignStmt)
			if !ok || zero.X != x || zero.Y != nil || len(zero.Init()) != 0 {
				return false
			}
			init = init[2:]
		}
	}
	if len(init) != 1 || init[0].Op() != ir.OINLMARK || len(init[0].Init()) != 0 || !m.block(fn.Body, body[:len(body)-1]) {
		return false
	}
	// The unified reader predates the ownership bounds proof. Only
	// transfer it after matching every guard and exit of the copy.
	for _, view := range m.views {
		view.SetBounded(true)
	}
	return true
}

func declaresInline(list, names ir.Nodes) bool {
	if len(list) != len(names) {
		return false
	}
	for i, n := range list {
		decl, ok := n.(*ir.Decl)
		if !ok || decl.Op() != ir.ODCL || decl.X != names[i] || len(decl.Init()) != 0 {
			return false
		}
	}
	return true
}

func (m *viewInline) block(original, inlined ir.Nodes) bool {
	if len(original) != len(inlined) {
		return false
	}
	for i, n := range original {
		if len(n.Init()) != 0 || len(inlined[i].Init()) != 0 {
			return false
		}
		switch src := n.(type) {
		case *ir.IfStmt:
			dst, ok := inlined[i].(*ir.IfStmt)
			if !ok || !m.expr(src.Cond, dst.Cond) || !m.block(src.Body, dst.Body) || !m.block(src.Else, dst.Else) {
				return false
			}
		case *ir.ReturnStmt:
			dst, ok := inlined[i].(*ir.BlockStmt)
			if !ok || !m.returned(src.Results, dst.List) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (m *viewInline) returned(values, body ir.Nodes) bool {
	if m.delay {
		n := len(m.results)
		if len(body) < n || !declaresInline(body[:n], m.results) {
			return false
		}
		body = body[n:]
	}
	if len(body) != 2 || len(body[0].Init()) != 0 || len(body[1].Init()) != 0 {
		return false
	}
	as, ok := body[0].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || !slices.Equal(as.Lhs, m.results) || len(as.Rhs) != len(values) || len(values) != len(m.results) {
		return false
	}
	for i, v := range values {
		if !m.expr(v, as.Rhs[i]) {
			return false
		}
	}
	jump, ok := body[1].(*ir.BranchStmt)
	return ok && jump.Op() == ir.OGOTO && jump.Label == m.exit
}

func (m *viewInline) expr(a, b ir.Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Op() != b.Op() || !types.IdenticalStrict(a.Type(), b.Type()) || len(a.Init()) != 0 || len(b.Init()) != 0 {
		return false
	}
	switch a.Op() {
	case ir.ONAME:
		return m.params[a] == b
	case ir.OLITERAL:
		return ir.SameSafeExpr(a, b)
	case ir.OSLICESTR:
		x, y := a.(*ir.SliceExpr), b.(*ir.SliceExpr)
		if !x.Bounded() || x.Max != nil || y.Max != nil || !m.expr(x.X, y.X) || !m.expr(x.Low, y.Low) || !m.expr(x.High, y.High) {
			return false
		}
		m.views = append(m.views, y)
		return true
	case ir.OLEN, ir.ONOT:
		return m.expr(a.(*ir.UnaryExpr).X, b.(*ir.UnaryExpr).X)
	case ir.OANDAND, ir.OOROR:
		x, y := a.(*ir.LogicalExpr), b.(*ir.LogicalExpr)
		return m.expr(x.X, y.X) && m.expr(x.Y, y.Y)
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OADD, ir.OSUB:
		x, y := a.(*ir.BinaryExpr), b.(*ir.BinaryExpr)
		return x.RType == nil && y.RType == nil && m.expr(x.X, y.X) && m.expr(x.Y, y.Y)
	}
	return false
}
