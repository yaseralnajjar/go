// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A receive installs one owner and may also produce an independent
// boolean. Keep that boolean private until the cancellation check.
type sliceReceives map[*ir.UnaryExpr]*ir.Name

// Normalize channel loops, discarded messages and comma-ok declarations
// before inferring frame owners. All paths then use the same acquisition,
// loan and cleanup checks as a single-value receive.
func (r sliceReceives) statement(fn *ir.Func, stmt ir.Node) ir.Nodes {
	pos := stmt.Pos()
	switch n := stmt.(type) {
	case *ir.SelectStmt:
		for _, cc := range n.Cases {
			r.selectReceive(fn, cc)
		}
	case *ir.RangeStmt:
		ch, ok := n.X.(*ir.Name)
		if !ok || !ch.Type().IsChan() || !fixedSlice(ch.Type().Elem()) || n.Label != nil || n.Value != nil {
			return nil
		}
		// A checked shared handle is immutable, so every iteration
		// receives from the channel evaluated at loop entry.
		key, _ := n.Key.(*ir.Name)
		if n.Key != nil && !ir.IsBlank(n.Key) && (!n.Def || key == nil || key.Defn != n || key.Addrtaken() || key.IsClosureVar()) {
			return nil
		}
		recv := ir.NewUnaryExpr(pos, ir.ORECV, ch)
		as := sliceBinding(fn, recv, key)
		ready := typecheck.TempAt(pos, fn, types.Types[types.TBOOL])
		r[recv] = ready
		done := ir.NewUnaryExpr(pos, ir.ONOT, ready)
		exit := ir.NewIfStmt(pos, done, ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}, nil)
		loop := ir.NewForStmt(pos, nil, nil, nil, append(ir.Nodes{as, exit}, n.Body...), false)
		loop.SetInit(ir.TakeInit(n))
		return ir.Nodes{typecheck.Stmt(loop)}
	case *ir.IfStmt:
		if len(n.Init()) == 1 {
			if init := r.pair(fn, n.Init()[0]); init != nil {
				n.SetInit(nil)
				return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(pos, append(init, n)))}
			}
		}
	case *ir.AssignListStmt:
		return r.pair(fn, n)
	case *ir.AssignStmt:
		if !ir.IsBlank(n.X) || n.Def || len(n.Init()) != 0 {
			return nil
		}
		stmt = n.Y
	}
	recv, ok := stmt.(*ir.UnaryExpr)
	if !ok || recv.Op() != ir.ORECV || len(recv.Init()) != 0 || !fixedSlice(recv.X.Type().Elem()) {
		return nil
	}
	// A discarded result dies at the end of this statement.
	as := sliceBinding(fn, ir.NewUnaryExpr(pos, ir.ORECV, recv.X), nil)
	return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{as}))}
}

func sliceBinding(fn *ir.Func, recv *ir.UnaryExpr, dst *ir.Name) ir.Node {
	pos := recv.Pos()
	as := ir.NewAssignStmt(pos, dst, recv)
	if dst == nil || ir.IsBlank(dst) {
		bindOwnerSlot(fn, as, recv.X.Type().Elem())
	} else {
		as.Def, dst.Defn = true, as
		as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, dst))
	}
	return typecheck.Stmt(as)
}

// A receive can replace two existing locals. Validate both destinations
// before making a temporary owner. No store can then fault or expose the
// boolean before the corresponding slice has been installed.
func sliceReceiveReplacement(fn *ir.Func, as *ir.AssignListStmt, recv *ir.UnaryExpr) bool {
	if as.Def || len(as.Init()) != 0 || len(as.Lhs) != 2 || ir.IsBlank(as.Lhs[0]) {
		return false
	}
	for i, typ := range []*types.Type{recv.Type(), types.Types[types.TBOOL]} {
		x, ok := as.Lhs[i].(*ir.Name)
		if i == 1 && ir.IsBlank(as.Lhs[i]) {
			continue
		}
		if !ok || x.Class != ir.PAUTO || !sourceName(fn, x) || x.Addrtaken() || !types.Identical(x.Type(), typ) {
			return false
		}
	}
	return true
}

func sliceReceivePair(as *ir.AssignListStmt, selected ir.Node) *ir.UnaryExpr {
	if as == nil || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || len(as.Rhs) != 2 {
		return nil
	}
	recv := receiveTemporaries(as, selected)
	if recv == nil || !fixedSlice(recv.Type()) {
		return nil
	}
	return recv
}

func (r sliceReceives) pair(fn *ir.Func, stmt ir.Node) ir.Nodes {
	as, _ := stmt.(*ir.AssignListStmt)
	recv := sliceReceivePair(as, nil)
	if recv == nil {
		return nil
	}
	if sliceReceiveReplacement(fn, as, recv) {
		return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(as.Pos(), r.bindPair(fn, as, recv)))}
	}
	if ir.IsBlank(as.Lhs[1]) && !ir.IsBlank(as.Lhs[0]) {
		dst, ok := as.Lhs[0].(*ir.Name)
		if !ok || !as.Def || dst.Defn != as || !recordDecl(as, dst) || !types.Identical(dst.Type(), recv.Type()) {
			return nil
		}
		return ir.Nodes{sliceBinding(fn, recv, dst)}
	}
	if !receiveBindings(as, recv, false) {
		return nil
	}
	bindings := r.bindPair(fn, as, recv)
	if ir.IsBlank(as.Lhs[0]) {
		// End the temporary lifetime before publishing the status.
		bindings[0] = typecheck.Stmt(ir.NewBlockStmt(stmt.Pos(), ir.Nodes{bindings[0]}))
	}
	return bindings
}

func (r sliceReceives) bindPair(fn *ir.Func, as *ir.AssignListStmt, recv *ir.UnaryExpr) ir.Nodes {
	dst := as.Lhs[0].(*ir.Name)
	var body ir.Nodes
	if !as.Def && !ir.IsBlank(dst) {
		tmp := stageSliceOperand(fn, &body, dst, recv)
		body.Append(typecheck.Stmt(ir.NewAssignStmt(as.Pos(), dst, tmp)))
	} else {
		body.Append(sliceBinding(fn, recv, dst))
	}
	status := as.Lhs[1].(*ir.Name)
	if ir.IsBlank(status) {
		return body
	}
	ready := typecheck.TempAt(as.Pos(), fn, types.Types[types.TBOOL])
	r[recv] = ready
	set := ir.NewAssignStmt(as.Pos(), status, ready)
	if as.Def {
		set.Def, status.Defn = true, set
		set.PtrInit().Append(ir.NewDecl(as.Pos(), ir.ODCL, status))
	}
	return append(body, typecheck.Stmt(set))
}

// Restore the declaration on the communication itself. The select
// lowering will move it to the start of the winning switch arm, after
// readiness is known. No losing arm acquires an allocation.
func (r sliceReceives) selectReceive(fn *ir.Func, cc *ir.CommClause) {
	as, ok := cc.Comm.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OSELRECV2 || len(as.Lhs) != 2 || len(as.Rhs) != 1 || len(cc.Init()) != 0 {
		return
	}
	recv, ok := as.Rhs[0].(*ir.UnaryExpr)
	if !ok || recv.Op() != ir.ORECV || recv.X.Op() != ir.ONAME || !fixedSlice(recv.X.Type().Elem()) || len(recv.Init()) != 0 {
		return
	}
	if len(cc.Body) != 0 {
		if pair, ok := cc.Body[0].(*ir.AssignListStmt); ok && sliceReceivePair(pair, as) == recv &&
			(receiveBindings(pair, recv, false) || sliceReceiveReplacement(fn, pair, recv)) {
			bindings := r.bindPair(fn, pair, recv)
			cc.Comm = bindings[0]
			cc.Body = append(bindings[1:], cc.Body[1:]...)
			return
		}
	}
	dst, ok := as.Lhs[0].(*ir.Name)
	if !ok || !ir.IsBlank(as.Lhs[1]) {
		return
	}
	if ir.IsBlank(dst) {
		if as.Def || len(as.Init()) != 0 {
			return
		}
		cc.Comm = sliceBinding(fn, recv, nil)
	} else if sliceReceiveReplacement(fn, as, recv) {
		bindings := r.bindPair(fn, as, recv)
		cc.Comm = bindings[0]
		cc.Body = append(bindings[1:], cc.Body...)
	} else if as.Def && types.Identical(dst.Type(), recv.X.Type().Elem()) {
		if decl := selectDefinition(dst, as, recv); decl != nil {
			cc.Comm = decl
		}
	}
}
