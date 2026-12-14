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
	as, ok := n.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || !as.Def || len(as.Lhs) != 2 || len(as.Rhs) != 2 || len(as.Init()) != 2 {
		return nil
	}
	first, ok := as.Rhs[0].(*ir.ConvExpr)
	if !ok || first.Op() != ir.OCONVNOP || len(first.Init()) != 1 {
		return nil
	}
	inner, ok := first.Init()[0].(*ir.AssignListStmt)
	if !ok || inner.Op() != ir.OAS2RECV || !inner.Def || len(inner.Rhs) != 1 || len(inner.Lhs) != 2 || len(inner.Init()) != 2 {
		return nil
	}
	recv, ok := inner.Rhs[0].(*ir.UnaryExpr)
	if !ok || recv.Op() != ir.ORECV || !pointer(recv.Type()) || len(recv.Init()) != 0 || recv.X.Op() != ir.ONAME ||
		first.X != inner.Lhs[0] || as.Rhs[1] != inner.Lhs[1] || !types.Identical(first.Type(), recv.Type()) {
		return nil
	}
	for i, want := range []*types.Type{recv.Type(), types.Types[types.TBOOL]} {
		for _, a := range []*ir.AssignListStmt{as, inner} {
			decl, ok := a.Init()[i].(*ir.Decl)
			v, named := a.Lhs[i].(*ir.Name)
			if !ok || !named || decl.X != v || len(decl.Init()) != 0 || ir.IsBlank(v) || v.Defn != a ||
				v.Class != ir.PAUTO || v.IsClosureVar() || v.Addrtaken() || v.AutoTemp() != (a == inner) || !types.Identical(v.Type(), want) {
				return nil
			}
		}
	}
	return recv
}

type receiveGuard struct {
	owner   *ir.Name
	negated bool
}

// Require the test to follow the receive immediately. After entering
// the successful edge, normal joins and moves determine liveness. A
// later test of the same Boolean cannot resurrect a moved owner.
func (c *checker) optionalPointer(n, next ir.Node) ir.Node {
	cond, ok := next.(*ir.IfStmt)
	if !ok || len(cond.Init()) != 0 || len(cond.Cond.Init()) != 0 {
		return nil
	}
	recv := optionalReceive(n)
	if recv == nil || !c.shared[recv.X] {
		return nil
	}
	as := n.(*ir.AssignListStmt)
	p, status := as.Lhs[0].(*ir.Name), as.Lhs[1].(*ir.Name)
	test := cond.Cond
	negated := test.Op() == ir.ONOT
	if negated {
		test = test.(*ir.UnaryExpr).X
	}
	if _, captured := c.captureDrops[p]; test != status || p.Curfn != c.fn || status.Curfn != c.fn || captured || c.live[p] != 0 {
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
	ready := ir.NewAssignStmt(pos, status, ir.NewBinaryExpr(pos, ir.ONE, p, ir.NewNilExpr(pos, p.Type())))
	ready.Def = true
	status.Defn = ready
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(body, ready)))
}
