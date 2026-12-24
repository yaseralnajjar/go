// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Split unconditional receives into ordinary local declarations before
// channel analysis. The existing receive path checks each operation and
// emits its cancellation edge. Do not move a receive past a call, a
// possible fault, a mutable load, or a short-circuit decision.
func lowerReceiveValues(fn *ir.Func) {
	if !ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.ORECV }) {
		return
	}
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if sel, ok := stmt.(*ir.SelectStmt); ok {
			for _, cc := range sel.Cases {
				stageSelectedOwner(fn, cc)
			}
			return nil
		}
		var plan receivePlan
		if !plan.collect(stmt) || !plan.hasReceive {
			return nil
		}
		var body ir.Nodes
		for _, slot := range plan.slots {
			value := *slot
			as := ir.NewAssignStmt(value.Pos(), ir.BlankNode, value)
			*slot = bindOwnerSlot(fn, as, value.Type())
			body.Append(typecheck.Stmt(as))
		}
		return append(body, stmt)
	})
}

// A select evaluates its receive destination only after choosing the arm.
// Turn "case p = <-ch:" into "case tmp := <-ch: p = tmp". A losing arm
// never touches p. A winner uses the usual checked receive and replacement
// paths, including cleanup of both generations on cancellation.
func stageSelectedOwner(fn *ir.Func, cc *ir.CommClause) {
	as, ok := cc.Comm.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OSELRECV2 || as.Def || len(as.Init()) != 0 ||
		len(as.Lhs) != 2 || !ir.IsBlank(as.Lhs[1]) || len(as.Rhs) != 1 {
		return
	}
	p, ok := as.Lhs[0].(*ir.Name)
	if !ok || ir.IsBlank(p) || p.Class != ir.PAUTO || p.Curfn != fn || !pointer(p.Type()) {
		return
	}
	recv, ok := as.Rhs[0].(*ir.UnaryExpr)
	if !ok || recv.Op() != ir.ORECV || len(recv.Init()) != 0 || !types.Identical(p.Type(), recv.Type()) {
		return
	}

	// Match the original declaration retained by type checking on a
	// one-result select receive. selectCase restores it on the winning edge.
	def := ir.NewAssignStmt(as.Pos(), ir.BlankNode, recv)
	tmp := bindOwnerSlot(fn, def, recv.Type())
	as.Def = true
	as.Lhs[0] = tmp
	as.SetInit(def.Init())
	store := typecheck.Stmt(ir.NewAssignStmt(as.Pos(), p, tmp))
	cc.Body = append(ir.Nodes{store}, cc.Body...)
}

// Only edit the tree once the entire operand list has been checked.
// Slots are collected in Go evaluation order, including repeated reads
// of the same channel.
type receivePlan struct {
	sending    ir.Node
	slots      []*ir.Node
	hasReceive bool
}

func (p *receivePlan) collect(stmt ir.Node) bool {
	for _, init := range stmt.Init() {
		if init.Op() != ir.ODCL || len(init.Init()) != 0 {
			return false
		}
	}
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if n.Y == nil {
			return false
		}
		if n.Y.Op() == ir.ORECV {
			// A declaration already owns its incoming result. For a
			// replacement keep the old owner until the receive succeeds,
			// just as for one operand of a simultaneous assignment.
			x, ok := n.X.(*ir.Name)
			if !ok || n.Def || x.Defn == n || ir.IsBlank(x) || !pointer(n.Y.Type()) ||
				!types.Identical(x.Type(), n.Y.Type()) || len(n.Y.Init()) != 0 {
				return false
			}
			p.hasReceive = true
			p.slots = append(p.slots, &n.Y)
			return true
		}
		if n.X.Op() == ir.ONAME {
			return p.value(&n.Y)
		}
		// Evaluate the receives in order before checking the destination
		// bounds. Neither the header nor the index can change while parked.
		idx := receiveDestination(n)
		return idx != nil && scalar(idx.Type()) && stableInput(idx.X) && stableInput(idx.Index) && p.operand(&n.Y)
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || len(n.Rhs) != len(n.Lhs) {
			return false
		}
		for _, x := range n.Lhs {
			// Keep slice replacements intact until packet layout
			// selection and the common slice acquisition pass.
			if x.Op() != ir.ONAME || !n.Def && x.Type() != nil && x.Type().IsSlice() {
				return false
			}
		}
		if pointerAssignment(n) {
			return p.replacement(n.Rhs)
		}
		return p.list(n.Rhs)
	case *ir.AssignOpStmt:
		return n.X.Op() == ir.ONAME && stableInput(n.X) && nonTrappingArithmetic(n.AsOp) && n.Y.Op() != ir.ORECV && p.value(&n.Y)
	case *ir.SendStmt:
		if n.Chan.Op() != ir.ONAME {
			return false
		}
		p.sending = n.Chan
		return p.value(&n.Value)
	case *ir.ReturnStmt:
		if len(n.Results) == 1 {
			return p.value(&n.Results[0])
		}
		return p.list(n.Results)
	case *ir.CallExpr:
		return p.call(n)
	}
	return false
}

// Evaluate calls and receives in source order. Each result gets its
// own local so panic or cancellation releases all earlier acquisitions
// without writing any destination. The ordinary binding and replacement
// checks still have to prove result ownership and every move.
func (p *receivePlan) replacement(rhs ir.Nodes) bool {
	for i, v := range rhs {
		if len(v.Init()) != 0 {
			return false
		}
		switch n := v.(type) {
		case *ir.BasicLit, *ir.Name:
			if !stableInput(v) {
				return false
			}
		case *ir.CallExpr:
			// A scalar argument must be stable across suspension. Keep
			// nested calls and loads out of this transformation.
			fn := directTarget(n)
			if fn == nil || n.GoDefer || n.IsDDD || fn.Type().Recv() != nil ||
				fn.Type().NumResults() != 1 || !scalarArguments(n, fn.Type()) ||
				!pointer(n.Type()) && !scalar(n.Type()) {
				return false
			}
			for _, arg := range n.Args {
				if len(arg.Init()) != 0 || arg.Op() != ir.ONAME && arg.Op() != ir.OLITERAL || !stableInput(arg) {
					return false
				}
			}
			p.slots = append(p.slots, &rhs[i])
		case *ir.UnaryExpr:
			if n.Op() != ir.ORECV || n.X.Op() != ir.ONAME || !stableInput(n.X) ||
				!pointer(n.Type()) && !scalar(n.Type()) {
				return false
			}
			p.hasReceive = true
			p.slots = append(p.slots, &rhs[i])
		default:
			return false
		}
	}
	return true
}

func (p *receivePlan) value(slot *ir.Node) bool {
	if call, ok := (*slot).(*ir.CallExpr); ok {
		return p.call(call)
	}
	return p.operand(slot)
}

func (p *receivePlan) call(call *ir.CallExpr) bool {
	if len(call.Init()) != 0 || call.GoDefer {
		return false
	}
	switch call.Op() {
	case ir.OPRINT, ir.OPRINTLN:
	case ir.OCALLFUNC:
		// A static method's receiver is the first operand. Apply the
		// same ordering checks to it as to explicit arguments.
		if call.IsDDD || len(call.Fun.Init()) != 0 || staticTarget(call) == nil {
			return false
		}
	default:
		return false
	}
	return p.list(call.Args)
}

// Stage scalar calls at their own position in the list. A call can
// borrow storage and must return before a later receive can park.
// Inputs inside the call stay together unless they too contain a
// receive. Leave lists without receives on the ordinary lowering path.
func (p *receivePlan) list(values ir.Nodes) bool {
	for i, v := range values {
		if call, ok := v.(*ir.CallExpr); ok && staticTarget(call) != nil {
			if call.GoDefer || call.IsDDD || len(call.Init()) != 0 || call.Type() == nil || !scalar(call.Type()) {
				return false
			}
			if ir.Any(call, func(n ir.Node) bool { return n.Op() == ir.ORECV }) && !p.call(call) {
				return false
			}
			p.slots = append(p.slots, &values[i])
			continue
		}
		if !p.operand(&values[i]) {
			return false
		}
	}
	return true
}

func receiveBinary(op ir.Op) bool {
	switch op {
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGE, ir.OGT:
		return true
	}
	return nonTrappingArithmetic(op)
}

func (p *receivePlan) operand(slot *ir.Node) bool {
	v := *slot
	if len(v.Init()) != 0 {
		return false
	}
	switch n := v.(type) {
	case *ir.BasicLit:
		return true
	case *ir.Name:
		return scalar(n.Type()) && stableInput(n)
	case *ir.AddrExpr:
		// Taking the address of a variable neither reads its contents
		// nor faults. Leave it at the call, where the normal borrow
		// checks still apply. Do not defer a field or index evaluation.
		return n.Op() == ir.OADDR && n.X.Op() == ir.ONAME && len(n.X.Init()) == 0
	case *ir.UnaryExpr:
		switch n.Op() {
		case ir.ORECV:
			if !wordValue(n.Type()) && !fixedSlice(n.Type()) || n.X.Op() != ir.ONAME && n.X.Op() != ir.ODOTTYPE || n.X == p.sending {
				return false
			}
			p.hasReceive = true
			p.slots = append(p.slots, slot)
			return true
		case ir.OLEN, ir.OCAP:
			return n.X.Op() == ir.ORECV && fixedSlice(n.X.Type()) && p.operand(&n.X)
		case ir.ONOT, ir.ONEG, ir.OBITNOT:
			return p.operand(&n.X)
		}
	case *ir.SelectorExpr:
		// A value field is a projection of the received copy. Walking
		// back to the receive never evaluates an implicit pointer load.
		return n.Op() == ir.ODOT && aggregateWord(n.X.Type()) && p.operand(&n.X)
	case *ir.IndexExpr:
		// A constant in range cannot fault before a later receive.
		t := n.X.Type()
		return t.IsArray() && aggregateWord(t) && n.Index.Op() == ir.OLITERAL &&
			len(n.Index.Init()) == 0 && ir.Int64Val(n.Index) >= 0 && ir.Int64Val(n.Index) < t.NumElem() && p.operand(&n.X)
	case *ir.ConvExpr:
		return (n.Op() == ir.OCONV || n.Op() == ir.OCONVNOP) && scalar(n.Type()) && scalar(n.X.Type()) && p.operand(&n.X)
	case *ir.BinaryExpr:
		return receiveBinary(n.Op()) && scalar(n.Type()) && p.operand(&n.X) && p.operand(&n.Y)
	}
	return false
}
