// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Keep simultaneous pointer moves together for the replacement audit.
// A scalar operand may read the previous owner after a call, or fail
// after an earlier store. Expose these boundaries to the usual lifetime
// and unwind passes before they decide which generations are live.
func (s *storePlanner) mixed(n *ir.AssignListStmt) ir.Nodes {
	if !pointerAssignment(n) {
		return nil
	}
	var moves ir.NameSet
	expand := false
	fresh := n.Def
	for i, x := range n.Lhs {
		dst, ok := x.(*ir.Name)
		if !ok {
			return nil
		}
		if dst.Defn != n {
			fresh = false
		}
		if pointer(dst.Type()) {
			if src, ok := n.Rhs[i].(*ir.Name); ok {
				moves.Add(src)
			} else if !expand && len(tempOperands(s.fn, n.Rhs[i])) != 0 {
				// A nested argument must finish at its own call. A
				// later factory may change the inputs of that check.
				expand = true
			}
		} else if !scalar(dst.Type()) {
			return nil
		} else if !stableInput(n.Rhs[i]) {
			expand = true
		}
	}
	if !expand {
		return nil
	}
	for _, init := range n.Init() {
		if init.Op() != ir.ODCL || len(init.Init()) != 0 {
			return nil
		}
	}
	plan := storePlan{at: make([][]*ir.Node, len(n.Rhs))}
	var writes ir.AssignmentWrites
	end := len(n.Lhs)
	for i, v := range n.Rhs {
		slot := &n.Rhs[i]
		dst := n.Lhs[i].(*ir.Name)
		if pointer(dst.Type()) {
			if i >= end && len(moves) != 0 {
				// A store could displace an input of a later move.
				reject(n, "mixed assignment cannot interrupt pointer moves with a failing operand")
				return nil
			}
			if v.Op() != ir.OADDR && len(v.Init()) != 0 {
				return nil
			}
			switch v.Op() {
			case ir.ONAME, ir.ONEW:
			case ir.OCALLFUNC:
				call := v.(*ir.CallExpr)
				if !freshPointerCall(call, true) || relaySource(call) != nil {
					return nil
				}
				plan.calls = append(plan.calls, slot)
			case ir.OADDR:
				if newInitializer(s.fn, v) == nil {
					return nil
				}
				plan.calls = append(plan.calls, slot)
			default:
				return nil
			}
		} else {
			order := operandOrder{moves: moves}
			if !order.collect(slot) {
				return nil
			}
			plan.calls = append(plan.calls, order.early...)
			save := s.affected(&writes, v)
			if len(order.late) != 0 && !save && i != 0 && !fresh {
				// A short declaration must keep its declaration list.
				if n.Def || len(n.Init()) != 0 {
					return nil
				}
				end = min(end, i)
			}
			if !save && i >= end {
				// In p,n=q,*q/i, read q before the move but check
				// the division only after p has received ownership.
				plan.saved = append(plan.saved, order.loads...)
			}
			plan.operand(i, slot, order, save || i < end)
		}
		s.record(&writes, n, dst)
	}
	var body ir.Nodes
	for _, slot := range plan.calls {
		v := *slot
		if v.Op() == ir.OADDR {
			as := ir.NewAssignStmt(v.Pos(), ir.BlankNode, v)
			*slot = bindOwnerSlot(s.fn, as, v.Type())
			init := initializedNew(s.fn, typecheck.Stmt(as))
			if len(init) == 0 {
				reject(n, "cannot stage initialized owner")
				return nil
			}
			body = append(body, init...)
		} else {
			body = stageSlots(s.fn, []*ir.Node{slot}, body)
		}
		if pointer(v.Type()) {
			s.slots.pending.Add((*slot).(*ir.Name))
			if call, ok := v.(*ir.CallExpr); ok {
				s.factories = append(s.factories, call)
			}
		}
	}
	return plan.commit(s.fn, n, end, body)
}
