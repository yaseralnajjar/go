// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// optionalReceive recognizes the frontend's exact temporary pair for
// p, ok := <-ch. Neither the result conversions nor the declarations
// may perform other operations, particularly another receive.
func optionalReceive(n ir.Node) *ir.UnaryExpr {
	return receivePairSource(n, nil)
}

// The reader separates a select's receive from the assignment of its
// two temporaries. Match both halves before treating the pair as guarded.
func selectedPair(cc *ir.CommClause) *ir.AssignListStmt {
	if len(cc.Init()) != 0 || len(cc.Body) == 0 || cc.Comm == nil || cc.Comm.Op() != ir.OSELRECV2 {
		return nil
	}
	if receivePairSource(cc.Body[0], cc.Comm) == nil {
		return nil
	}
	return cc.Body[0].(*ir.AssignListStmt)
}

func receivePairSource(n, selected ir.Node) *ir.UnaryExpr {
	recv := typedReceivePair(n, selected)
	if recv == nil || !pointer(recv.Type()) {
		return nil
	}
	return recv
}

// Match the typed receive before choosing a storage representation.
// Packet lowering uses this shape before the payload is pointer-free.
func typedReceivePair(n, selected ir.Node) *ir.UnaryExpr {
	as, ok := n.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || len(as.Rhs) != 2 {
		return nil
	}
	recv := receiveTemporaries(as, selected)
	if recv == nil || !receiveBindings(as, recv, false) {
		return nil
	}
	return recv
}

// The frontend stores the receive and its status in two private
// temporaries. Check the complete definition and both uses before
// replacing them with a single worker operation.
func receiveTemporaries(as *ir.AssignListStmt, selected ir.Node) *ir.UnaryExpr {
	first, ok := as.Rhs[0].(*ir.ConvExpr)
	if !ok || first.Op() != ir.OCONVNOP {
		return nil
	}
	op := ir.OSELRECV2
	if selected == nil {
		if len(first.Init()) != 1 {
			return nil
		}
		selected = first.Init()[0]
		op = ir.OAS2RECV
	} else if len(first.Init()) != 0 {
		return nil
	}
	inner, ok := selected.(*ir.AssignListStmt)
	if !ok || inner.Op() != op || !inner.Def || len(inner.Rhs) != 1 || len(inner.Lhs) != 2 || len(inner.Init()) != 2 {
		return nil
	}
	recv, ok := inner.Rhs[0].(*ir.UnaryExpr)
	if !ok || recv.Op() != ir.ORECV || len(recv.Init()) != 0 || recv.X.Op() != ir.ONAME ||
		first.X != inner.Lhs[0] || as.Rhs[1] != inner.Lhs[1] || !types.Identical(first.Type(), recv.Type()) {
		return nil
	}
	if !receiveBindings(inner, recv, true) {
		return nil
	}
	return recv
}

func receiveBindings(as *ir.AssignListStmt, recv *ir.UnaryExpr, temporary bool) bool {
	// A blank first destination consumes the pointer without exposing
	// an owner. Its bool result can be declared, assigned, or ignored.
	if !temporary && ir.IsBlank(as.Lhs[0]) {
		status, ok := as.Lhs[1].(*ir.Name)
		if !ok {
			return false
		}
		if ir.IsBlank(status) {
			return !as.Def && len(as.Init()) == 0
		}
		if status.Class != ir.PAUTO || status.AutoTemp() || status.IsClosureVar() || status.Addrtaken() || status.Type() != types.Types[types.TBOOL] {
			return false
		}
		if !as.Def {
			return len(as.Init()) == 0
		}
		if len(as.Init()) != 1 || status.Defn != as {
			return false
		}
		decl, ok := as.Init()[0].(*ir.Decl)
		return ok && decl.X == status && len(decl.Init()) == 0
	}
	if !as.Def || len(as.Init()) != 2 {
		return false
	}
	for i, want := range []*types.Type{recv.Type(), types.Types[types.TBOOL]} {
		decl, ok := as.Init()[i].(*ir.Decl)
		v, named := as.Lhs[i].(*ir.Name)
		if !ok || !named || decl.X != v || len(decl.Init()) != 0 || ir.IsBlank(v) || v.Defn != as ||
			v.Class != ir.PAUTO || v.IsClosureVar() || v.Addrtaken() || v.AutoTemp() != temporary || !types.Identical(v.Type(), want) {
			return false
		}
	}
	return true
}

type receiveGuard struct {
	owner   *ir.Name
	negated bool
}

// A shared pointer receive can be followed by unrelated work before
// either binding is used. Find the first statement touching each pair
// in a single pass over the block. A reference in a nested statement,
// a hidden operand or a closure counts as a use of the enclosing
// statement. Never look past an earlier use to find a better guard.
func (c *checker) receiveTests(body ir.Nodes) map[ir.Node]*ir.IfStmt {
	if len(c.shared) == 0 && len(c.workers.channels) == 0 {
		return nil
	}
	var tests map[ir.Node]*ir.IfStmt
	var pending map[*ir.Name]*ir.AssignListStmt
	var current *ir.IfStmt
	use := func(x *ir.Name) {
		if pair := pending[x]; pair != nil {
			delete(pending, pair.Lhs[0].(*ir.Name))
			delete(pending, pair.Lhs[1].(*ir.Name))
			if current != nil {
				if tests == nil {
					tests = make(map[ir.Node]*ir.IfStmt)
				}
				tests[pair] = current
			}
		}
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		switch v := n.(type) {
		case *ir.Name:
			use(v)
		case *ir.ClosureExpr:
			for _, x := range v.Func.ClosureVars {
				use(x.Canonical())
			}
		}
		return len(pending) == 0 || ir.DoChildrenWithHidden(n, visit)
	}
	for _, stmt := range body {
		if len(pending) != 0 {
			current, _ = stmt.(*ir.IfStmt)
			visit(stmt)
		}
		if stmt.Op() == ir.OAS2 && optionalReceive(stmt) != nil {
			as := stmt.(*ir.AssignListStmt)
			if ir.IsBlank(as.Lhs[0]) {
				continue
			}
			if pending == nil {
				pending = make(map[*ir.Name]*ir.AssignListStmt)
			}
			for _, v := range as.Lhs {
				pending[v.(*ir.Name)] = as
			}
		}
	}
	return tests
}

// The conditional drop is registered at the receive, including for
// exits before the test. Only the successful edge grants access. Joins
// and moves then determine liveness without consulting the status again.
func (c *checker) optionalPointer(n ir.Node, cond *ir.IfStmt) ir.Node {
	if len(cond.Init()) != 0 || len(cond.Cond.Init()) != 0 {
		return nil
	}
	recv := optionalReceive(n)
	if recv == nil || !c.shared[recv.X] {
		return nil
	}
	as := n.(*ir.AssignListStmt)
	p, status := as.Lhs[0].(*ir.Name), as.Lhs[1].(*ir.Name)
	_, negated, guarded := presenceGuard(cond.Cond, status)
	if _, captured := c.captureDrops[p]; ir.IsBlank(p) || !guarded || p.Curfn != c.fn || status.Curfn != c.fn || captured || c.live[p] != 0 {
		return nil
	}
	if c.receiveGuards == nil {
		c.receiveGuards = make(map[*ir.IfStmt]receiveGuard)
	}
	c.receiveGuards[cond] = receiveGuard{p, negated}
	c.declare(p)
	delete(c.live, p)
	c.guardDrop(p)
	c.heap = append(c.heap, p)
	pos := as.Pos()
	channel := typecheck.ConvNop(recv.X, types.Types[types.TUNSAFEPTR])
	call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipDrainPointer", p.Type().Elem()), ir.Nodes{channel}, false)
	body := append(ir.TakeInit(as), c.checkedExchange(pos, p, call)...)
	transfer := typecheck.Stmt(ir.NewBlockStmt(pos, append(body, receiveStatus(as, p, status))))
	if !selectedPointer(ir.Nodes{transfer}, recv.X, p, p, status, false) {
		reject(n, "unverified guarded pointer receive")
	}
	return transfer
}

func receiveStatus(as *ir.AssignListStmt, slot, status *ir.Name) *ir.AssignStmt {
	pos := as.Pos()
	ready := ir.NewAssignStmt(pos, status, ir.NewBinaryExpr(pos, ir.ONE, slot, ir.NewNilExpr(pos, slot.Type())))
	if as.Def {
		ready.Def = true
		status.Defn = ready
	}
	return ready
}
