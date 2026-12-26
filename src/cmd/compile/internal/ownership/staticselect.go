// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A private, initially empty buffered channel is writable. A nil channel
// is never writable. If every channel is local to a single select, we can
// prove the winner without scheduling. Evaluate ALL values in source order
// before committing that send. The normal ownership checks still see every
// acquisition, call and transfer.
func lowerPrivateSends(fn *ir.Func) {
	var found bool
	for _, stmt := range fn.Body {
		if stmt.Op() == ir.OSELECT {
			found = true
			break
		}
	}
	if !found {
		return
	}
	refs := make(map[*ir.Name]int)
	ir.VisitFuncAndClosures(fn, func(n ir.Node) {
		switch x := n.(type) {
		case *ir.Name:
			if x.Type() != nil && x.Type().IsChan() {
				refs[x.Canonical()]++
			}
		case *ir.Decl:
			refs[x.X.Canonical()]-- // exclude the declaration, keep the assignment
		}
	})
	defs := make(map[*ir.Name]*ir.AssignStmt)
	omit := make(map[ir.Node]bool)
	var body ir.Nodes
	for _, stmt := range fn.Body {
		switch n := stmt.(type) {
		case *ir.AssignStmt:
			x, ok := n.X.(*ir.Name)
			if ok && x.Class == ir.PAUTO && x.Curfn == fn && !x.Addrtaken() && x.Type().IsChan() && pointer(x.Type().Elem()) {
				if simpleDefinition(n, x) {
					defs[x] = n
				}
			}
		case *ir.SelectStmt:
			if plan := privateSends(n, defs, refs); plan != nil {
				body = append(body, plan.lower(fn, omit)...)
				continue
			}
		}
		body = append(body, stmt)
	}
	fn.Body = fn.Body[:0]
	for _, stmt := range body {
		if d, ok := stmt.(*ir.Decl); ok && omit[d.X] || omit[stmt] {
			continue
		}
		fn.Body = append(fn.Body, stmt)
	}
}

type privateSendPlan struct {
	winner   *ir.CommClause
	sends    []*ir.SendStmt
	disabled []*ir.AssignStmt
	receive  *ir.UnaryExpr
}

func privateSends(sel *ir.SelectStmt, defs map[*ir.Name]*ir.AssignStmt, refs map[*ir.Name]int) *privateSendPlan {
	if len(sel.Init()) != 0 || sel.Label != nil {
		return nil
	}
	var p privateSendPlan
	var fallback *ir.CommClause
	for _, clause := range sel.Cases {
		if len(clause.Init()) != 0 {
			return nil
		}
		if clause.Comm == nil {
			fallback = clause
			continue
		}
		send, ok := clause.Comm.(*ir.SendStmt)
		if !ok || len(send.Init()) != 0 || len(send.Value.Init()) != 0 {
			return nil
		}
		x, ok := send.Chan.(*ir.Name)
		if !ok || defs[x] == nil {
			return nil
		}
		def := defs[x]
		if def.Y == nil {
			if refs[x] != 2 {
				return nil
			}
			p.disabled = append(p.disabled, def)
		} else {
			mk, ok := def.Y.(*ir.MakeExpr)
			if !ok || mk.Op() != ir.OMAKECHAN || bound(mk.Len, -1) <= 0 || p.winner != nil {
				return nil // never choose between two enabled cases
			}
			p.winner = clause
			if refs[x] == 3 {
				p.receive = privateReceive(clause, x)
			}
			if refs[x] != 2 && p.receive == nil {
				return nil
			}
		}
		if !sendOperand(send.Value, def.Y != nil) {
			return nil
		}
		p.sends = append(p.sends, send)
	}
	if p.winner == nil {
		p.winner = fallback
	}
	if p.winner == nil || len(p.disabled) == 0 {
		return nil
	}
	return &p
}

// A single receive on the selected channel may occur under short circuit
// evaluation. With no other observers, the queue can give its sole item
// to a private slot at case entry. Dereferences remain at their original
// evaluation points. Never replace a repeated or captured receive.
func privateReceive(clause *ir.CommClause, x *ir.Name) *ir.UnaryExpr {
	var recv *ir.UnaryExpr
	for _, stmt := range clause.Body {
		if ir.Any(stmt, func(n ir.Node) bool {
			switch n.Op() {
			case ir.OFOR, ir.ORANGE, ir.OGOTO, ir.OCLOSURE, ir.OAS2RECV, ir.OSELECT, ir.ODEFER:
				return true
			case ir.ORECV:
				if v := n.(*ir.UnaryExpr); v.X == x {
					if recv != nil || len(v.Init()) != 0 {
						return true
					}
					recv = v
				}
			}
			return false
		}) {
			return nil
		}
	}
	return recv
}

// A relay returns its carrier unchanged. Hoisting a fresh carrier out of
// the call is safe only when no preceding operand has effects or can fault.
func sendOperand(value ir.Node, active bool) bool {
	arg := relaySource(value)
	if arg == nil {
		arg = value
	} else {
		for _, a := range value.(*ir.CallExpr).Args {
			if a == arg {
				break
			}
			if len(a.Init()) != 0 || a.Op() != ir.ONAME && a.Op() != ir.OLITERAL &&
				(a.Op() != ir.OADDR || a.(*ir.AddrExpr).X.Op() != ir.ONAME) {
				return false
			}
		}
	}
	if name, ok := arg.(*ir.Name); ok {
		return (active || arg != value) && name.Class == ir.PAUTO
	}
	call, ok := arg.(*ir.CallExpr)
	return ok && freshPointerCall(call, true)
}

func (p *privateSendPlan) lower(fn *ir.Func, omit map[ir.Node]bool) ir.Nodes {
	for _, d := range p.disabled {
		omit[d], omit[d.X] = true, true
	}
	var body ir.Nodes
	save := func(value ir.Node) *ir.Name {
		as := ir.NewAssignStmt(value.Pos(), ir.BlankNode, value)
		slot := bindOwnerSlot(fn, as, value.Type())
		body = append(body, typecheck.Stmt(as))
		return slot
	}
	for _, send := range p.sends {
		v := send.Value
		if arg := relaySource(v); arg != nil {
			if arg.Op() != ir.ONAME {
				call := v.(*ir.CallExpr)
				i, _ := resultParam(directTarget(call))
				call.Args[i] = save(arg)
				arg = call.Args[i]
			}
			body = append(body, typecheck.Stmt(ir.NewAssignStmt(v.Pos(), ir.BlankNode, v)))
			send.Value = arg
		} else if v.Op() != ir.ONAME {
			send.Value = save(v)
		}
	}
	if p.winner.Comm != nil {
		body = append(body, p.winner.Comm)
	}
	if p.receive != nil {
		slot := save(p.receive)
		var edit func(ir.Node) ir.Node
		edit = func(n ir.Node) ir.Node {
			if n == p.receive {
				return slot
			}
			ir.EditChildren(n, edit)
			return n
		}
		for i, n := range p.winner.Body {
			p.winner.Body[i] = edit(n)
		}
	}
	return append(body, typecheck.Stmt(ir.NewBlockStmt(p.winner.Pos(), p.winner.Body)))
}
