// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Model a dense range with its own saved limit and counter. Neither
// name is emitted or added to the function. A reassignment to the input
// header kills its equality with the saved length. Writing the user's
// key does not advance the counter, and a continue always visits the post.
func (g *flowGraph) cursorRange(fn *ir.Func, n *ir.RangeStmt) *ir.ForStmt {
	if !declarationsOnly(n.Init()) || len(n.X.Init()) != 0 {
		return nil
	}
	pos := n.Pos()
	word := types.Types[types.TINT]
	limit := n.X
	switch expr := n.X.(type) {
	case *ir.UnaryExpr:
		if expr.Op() != ir.OLEN || expr.Type() != word || !cursorHeaderType(expr.X.Type()) || n.Value != nil {
			return nil
		}
		if _, ok := expr.X.(*ir.Name); !ok || len(expr.X.Init()) != 0 {
			return nil
		}
	case *ir.Name:
		if view(expr.Type()) {
			length := ir.NewUnaryExpr(pos, ir.OLEN, expr)
			length.SetType(word)
			limit = length
		} else if expr.Type() != word || n.Value != nil {
			return nil
		}
	default:
		return nil
	}
	// A destination with its own evaluation or conversion must stay on
	// the ordinary range path. The value is arbitrary at every step.
	for _, dst := range []ir.Node{n.Key, n.Value} {
		if dst == nil {
			continue
		}
		if _, ok := dst.(*ir.Name); !ok || len(dst.Init()) != 0 {
			return nil
		}
	}
	if n.Key != nil && !ir.IsBlank(n.Key) && n.Key.Type() != word {
		return nil
	}
	if n.Value != nil && !ir.IsBlank(n.Value) {
		g.forward.values.blocked[n.Value.(*ir.Name)] = true
	}
	local := func(name string) *ir.Name {
		x := ir.NewNameAt(pos, fn.Sym().Pkg.Lookup(name), word)
		x.Class, x.Curfn = ir.PAUTO, fn
		g.uses[x] = nil
		return x
	}
	index, end := local(".rangeindex"), local(".rangeend")
	test := ir.NewBinaryExpr(pos, ir.OLT, index, end)
	test.SetType(types.Types[types.TBOOL])
	post := ir.NewAssignOpStmt(pos, ir.OADD, index, ir.NewInt(pos, 1))
	body := n.Body
	if n.Key != nil && !ir.IsBlank(n.Key) {
		body = append(ir.Nodes{ir.NewAssignStmt(pos, n.Key, index)}, body...)
	}
	loop := ir.NewForStmt(pos, ir.NewAssignStmt(pos, end, limit), test, post, body, false)
	loop.PtrInit().Append(ir.NewAssignStmt(pos, index, ir.NewZero(pos, word)))
	loop.Label = n.Label
	return loop
}
