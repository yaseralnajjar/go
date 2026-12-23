// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A choice is a saved branch decision, not a property of the enclosing
// expression. For a sum of n independently selected fields, projecting
// the whole statement can generate 2^n sums. Instead project each load
// into its own scalar local and evaluate the sum once.
//
// This is valid only within one uninterrupted evaluation. Do not move
// a read across a call, a receive, a conditional operand or a possible
// arithmetic fault. Projecting a place still has to prove every link
// initialized, record every loan and pass the ordinary guard audit.
func (g *recordGraph) stageReads(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, stmt ir.Node) ir.Node {
	var lhs, rhs ir.Nodes
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		lhs, rhs = ir.Nodes{n.X}, ir.Nodes{n.Y}
	case *ir.AssignOpStmt:
		lhs, rhs = ir.Nodes{n.X}, ir.Nodes{n.Y}
	case *ir.AssignListStmt:
		lhs, rhs = n.Lhs, n.Rhs
	case *ir.CallExpr:
		rhs = n.Args
	default:
		return nil
	}
	for _, x := range lhs {
		if !snapshotPlace(x) {
			return nil
		}
	}
	// A single outer call can keep its place after evaluating its
	// arguments. Require a local destination so there is no competing
	// selection on the left that might duplicate the call.
	callArgs := stmt.Op() == ir.OCALLFUNC
	if as, ok := stmt.(*ir.AssignStmt); ok && as.X.Op() == ir.ONAME && directTarget(as.Y) != nil {
		rhs = as.Y.(*ir.CallExpr).Args
		callArgs = true
	}
	var first *recordTest
	independent := false
	observe := func(place ir.Node) {
		if t := view.choiceOperand(place); t != nil {
			if first == nil {
				first = t
			} else if first != t {
				independent = true
			}
		}
	}
	for _, x := range lhs {
		observe(x)
	}
	splitStores := independent
	first, independent = nil, false
	for _, x := range rhs {
		if !snapshotExpr(x, observe) {
			return nil
		}
	}
	if as, ok := stmt.(*ir.AssignListStmt); ok && splitStores {
		return g.stageTuple(fn, site, view, as)
	}
	// Splitting once around the statement is cheaper when every
	// operand depends on the same decision. Direct calls, however,
	// must keep their identity for subsequent effect checks.
	if first == nil || !independent && !callArgs {
		return nil
	}

	var body ir.Nodes
	var rewrite func(ir.Node) ir.Node
	rewrite = func(x ir.Node) ir.Node {
		switch x.Op() {
		case ir.OLITERAL, ir.ONAME:
			return x
		case ir.ODEREF, ir.ODOT, ir.ODOTPTR, ir.OINDEX:
			test := view.choiceOperand(x)
			if test == nil {
				return x
			}
			pos := x.Pos()
			zero := ir.NewAssignStmt(pos, nil, nil)
			slot := declareOwnerSlot(fn, zero, x.Type())
			slot.Defn = nil
			zero.X = slot
			store := typecheck.Stmt(ir.NewAssignStmt(pos, slot, x))
			body.Append(typecheck.Stmt(zero), g.branchStore(fn, site, view, store, test))
			return slot
		}
		y := ir.Copy(x)
		ir.EditChildren(y, rewrite)
		return y
	}
	for i, x := range rhs {
		rhs[i] = rewrite(x)
	}
	if !callArgs {
		switch n := stmt.(type) {
		case *ir.AssignStmt:
			n.Y = rhs[0]
		case *ir.AssignOpStmt:
			n.Y = rhs[0]
		}
	}
	// Resolve any selected destinations together. This preserves the
	// two-phase evaluation of parallel assignments and aliasing stores.
	if test := view.choiceTest(stmt); test != nil {
		body.Append(g.branchStore(fn, site, view, stmt, test))
	} else {
		body.Append(g.project(fn, site, view)(stmt))
	}
	return typecheck.Stmt(ir.NewBlockStmt(stmt.Pos(), body))
}

// Scalar stores cannot change a pointer, a constant index or a saved
// decision. After evaluating all values, each destination therefore
// still denotes its original address. Project the stores in source
// order so the last one wins when two paths reach the same cell.
func (g *recordGraph) stageTuple(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, as *ir.AssignListStmt) ir.Node {
	if as.Op() != ir.OAS2 || len(as.Lhs) != len(as.Rhs) {
		return nil
	}
	for _, x := range as.Lhs {
		if x.Type() == nil || !scalar(x.Type()) {
			return nil
		}
	}
	var body ir.Nodes
	edit := g.project(fn, site, view)
	values := make(ir.Nodes, len(as.Rhs))
	for i, x := range as.Rhs {
		save := ir.NewAssignStmt(x.Pos(), nil, x)
		values[i] = bindOwnerSlot(fn, save, x.Type())
		body.Append(edit(typecheck.Stmt(save)))
	}
	for i, x := range as.Lhs {
		body.Append(edit(typecheck.Stmt(ir.NewAssignStmt(x.Pos(), x, values[i]))))
	}
	return typecheck.Stmt(ir.NewBlockStmt(as.Pos(), body))
}

// A snapshot place contains no evaluation other than field selection,
// constant array indexing and pointer loads. Bounds and pointer validity
// are independently checked on the projected statements.
func snapshotPlace(x ir.Node) bool {
	for x != nil && len(x.Init()) == 0 {
		switch x.Op() {
		case ir.ONAME:
			return true
		case ir.ODEREF:
			x = x.(*ir.StarExpr).X
		default:
			x, _ = recordStep(x)
		}
	}
	return false
}

func snapshotExpr(x ir.Node, read func(ir.Node)) bool {
	if x == nil || len(x.Init()) != 0 || x.Type() == nil || !scalar(x.Type()) {
		return false
	}
	switch n := x.(type) {
	case *ir.Name, *ir.BasicLit:
		return true
	case *ir.StarExpr, *ir.SelectorExpr, *ir.IndexExpr:
		if !snapshotPlace(n) {
			return false
		}
		read(n)
		return true
	case *ir.ConvExpr:
		return (n.Op() == ir.OCONV || n.Op() == ir.OCONVNOP) && n.TypeWord == nil && n.SrcRType == nil && n.ElemRType == nil && n.ElemElemRType == nil &&
			n.Type().IsInteger() && n.X.Type().IsInteger() && snapshotExpr(n.X, read)
	case *ir.UnaryExpr:
		switch n.Op() {
		case ir.ONEG, ir.ONOT, ir.OBITNOT, ir.OPLUS:
			return snapshotExpr(n.X, read)
		}
	case *ir.BinaryExpr:
		if n.RType != nil {
			return false
		}
		switch n.Op() {
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
		default:
			if !nonTrappingArithmetic(n.Op()) {
				return false
			}
		}
		return snapshotExpr(n.X, read) && snapshotExpr(n.Y, read)
	}
	return false
}
