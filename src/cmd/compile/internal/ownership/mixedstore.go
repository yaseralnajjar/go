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
	var expand, duplicate bool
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
				duplicate = duplicate || moves.Has(src)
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
	plan, ok := s.newPlan(n)
	if !ok {
		return nil
	}
	var writes ir.AssignmentWrites
	end := len(n.Lhs)
	for i, v := range n.Rhs {
		slot := &n.Rhs[i]
		dst := n.Lhs[i].(*ir.Name)
		if pointer(dst.Type()) {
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
	// Separate replacement checks cannot detect a source consumed
	// twice if an intervening write has already refilled the slot.
	if duplicate && end < len(n.Lhs) {
		reject(n, "cannot transfer the same owner twice")
		return nil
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
	body = stageSlots(s.fn, plan.saved, body)
	if end == len(n.Lhs) {
		return append(body, n)
	}
	return s.commitTransfers(n, &plan, end, body)
}

// Keep the initial simultaneous stores together. After the first
// fallible scalar, group adjacent transfers so swaps stay atomic.
func (s *storePlanner) commitTransfers(n *ir.AssignListStmt, plan *storePlan, prefix int, body ir.Nodes) ir.Nodes {
	first := make(map[*ir.Name]*ir.AssignListStmt)
	var publish *ir.AssignListStmt
	for i := 0; i < len(n.Lhs); {
		end := prefix
		if i >= prefix {
			if !pointer(n.Lhs[i].Type()) {
				body = plan.store(s.fn, n, i, body)
				i++
				continue
			}
			end = i + 1
			for end < len(n.Lhs) && pointer(n.Lhs[end].Type()) {
				end++
			}
		}
		// Appending a private slot must not overwrite the next group.
		group := ir.NewAssignListStmt(n.Pos(), ir.OAS2, n.Lhs[i:end:end], n.Rhs[i:end:end])
		group.SetTypecheck(1)
		for j, lhs := range group.Lhs {
			x := lhs.(*ir.Name)
			if plan.decls[x] == nil {
				continue
			}
			group.Def = true
			if !pointer(x.Type()) {
				plan.declare(group, x)
				continue
			}
			// A new owner is out of scope until the declaration
			// completes. Keep it in the pending suffix so a later
			// failure rolls it back before running user defers.
			if publish == nil {
				publish = ir.NewAssignListStmt(n.Pos(), ir.OAS2, nil, nil)
				publish.Def = true
				publish.SetTypecheck(1)
			}
			slot := declareOwnerSlot(s.fn, group, x.Type())
			s.slots.pending.Add(slot)
			group.Lhs[j] = slot
			plan.declare(publish, x)
			publish.Lhs.Append(x)
			publish.Rhs.Append(slot)
		}
		s.transferGroup(first, group)
		body = append(body, group)
		i = end
	}
	if publish != nil {
		body = append(body, publish)
	}
	return body
}

// A source always denotes the entry generation. If an earlier group
// replaces it, transfer that generation to a private slot as part of
// the first replacement. For p,n,q=q,42/i,p the groups become
//
//	p,hold = q,p
//	n = 42/i
//	q = hold
//
// A failing division drops hold. A successful transfer clears it.
// The existing move checks reject an observed q that cannot be empty
// on the failure edge. Reads within a group use replace's own snapshots.
func (s *storePlanner) transferGroup(first map[*ir.Name]*ir.AssignListStmt, group *ir.AssignListStmt) {
	for i, dst := range group.Lhs {
		if !pointer(dst.Type()) {
			continue
		}
		x := dst.(*ir.Name)
		if first[x] == nil {
			first[x] = group
		}
		src, ok := group.Rhs[i].(*ir.Name)
		if !ok {
			continue
		}
		writer := first[src]
		if writer == nil || writer == group {
			continue
		}
		hold := declareOwnerSlot(s.fn, writer, src.Type())
		writer.Def = true
		writer.Lhs.Append(hold)
		writer.Rhs.Append(src)
		s.slots.pending.Add(hold)
		group.Rhs[i] = hold
	}
}
