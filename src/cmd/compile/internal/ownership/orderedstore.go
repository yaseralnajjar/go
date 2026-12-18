// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Calls in the destination precede those in the source. A plain
// subscript can still change during either group. Save any computed
// index after the calls, then let the statement guard check the store.
func stageIndexedStore(fn *ir.Func, idx *ir.IndexExpr, value *ir.Node, op ir.Op, stmt ir.Node) ir.Nodes {
	var order operandOrder
	if !order.index(idx) {
		return nil
	}
	order.snapshot(&idx.Index)
	if !order.collect(value) {
		return nil
	}
	if idx.Type().IsInteger() && integerTrap(op, *value) {
		order.snapshot(value)
	}
	if len(order.early) == 0 && !order.indirect {
		return nil
	}
	return append(stageSlots(fn, append(order.early, order.late...), nil), stmt)
}

// Calls run in source order, starting with those in the destinations.
// Save operands affected by earlier writes before committing any store.
// Unaffected operands may fault at their own store. In a[0], x = 5, 6/i,
// a division by zero can leave the first element equal to 5.
type storePlan struct {
	calls, saved []*ir.Node
	at           [][]*ir.Node // checks local to each store
}

type storePlanner struct {
	fn         *ir.Func
	afterDefer map[*ir.AssignListStmt]bool
	captures   map[*ir.Name]bool
	slots      *ownerSlotPlan
	factories  []*ir.CallExpr
}

func (s *storePlanner) stage(n *ir.AssignListStmt) ir.Nodes {
	plan, ok := s.operands(n)
	if !ok {
		return nil
	}
	body := stageSlots(s.fn, plan.calls, nil)
	return plan.commit(s.fn, n, 0, body)
}

// A prefix of simultaneous owner transfers must pass through replace
// as a unit. Subsequent independent stores have separate failure edges.
func (p *storePlan) commit(fn *ir.Func, n *ir.AssignListStmt, end int, body ir.Nodes) ir.Nodes {
	body = stageSlots(fn, p.saved, body)
	lhs, rhs := n.Lhs, n.Rhs
	if end > 0 {
		n.Lhs, n.Rhs = lhs[:end:end], rhs[:end:end]
		body = append(body, n)
	}
	for i := end; i < len(lhs); i++ {
		body = stageSlots(fn, p.at[i], body)
		as := ir.NewAssignStmt(n.Pos(), lhs[i], rhs[i])
		body = append(body, typecheck.Stmt(as))
	}
	return body
}

// Affected operands are saved in full. Otherwise the calls have already
// run and only the intermediate checks need their own statements.
func (p *storePlan) operand(i int, slot *ir.Node, order operandOrder, save bool) {
	if directTarget(*slot) != nil || (*slot).Op() == ir.OLITERAL {
		return
	}
	if save {
		p.saved = append(p.saved, order.late...)
		if len(order.late) == 0 || order.late[len(order.late)-1] != slot {
			p.saved = append(p.saved, slot)
		}
	} else {
		p.at[i] = append(p.at[i], order.late...)
	}
}

// Do not change the IR until every destination and operand is known.
// In particular, a parallel assignment of owners has a different
// rollback protocol, even if only one destination owns its value.
func (s *storePlanner) operands(n *ir.AssignListStmt) (storePlan, bool) {
	if n.Op() != ir.OAS2 || n.Def || len(n.Init()) != 0 || len(n.Lhs) != len(n.Rhs) {
		return storePlan{}, false
	}
	indexed := false
	for _, x := range n.Lhs {
		if x.Op() == ir.OINDEX {
			indexed = true
			break
		}
	}
	if !indexed {
		return storePlan{}, false
	}
	plan := storePlan{at: make([][]*ir.Node, len(n.Lhs))}
	var rhsCalls []*ir.Node
	var writes ir.AssignmentWrites
	for i, x := range n.Lhs {
		var dst *ir.Name
		switch x := x.(type) {
		case *ir.Name:
			if !ir.IsBlank(x) && !scalar(x.Type()) {
				return storePlan{}, false
			}
			dst = x
		case *ir.IndexExpr:
			var order operandOrder
			if !order.index(x) {
				return storePlan{}, false
			}
			order.snapshot(&x.Index)
			plan.calls = append(plan.calls, order.early...)
			plan.operand(i, &x.Index, order, s.affected(&writes, x.Index))
			if x.X.Type().IsArray() {
				dst, _ = x.X.(*ir.Name)
			}
		default:
			return storePlan{}, false
		}
		var order operandOrder
		if y := n.Rhs[i]; y.Type() == nil || !scalar(y.Type()) || !order.collect(&n.Rhs[i]) {
			return storePlan{}, false
		}
		rhsCalls = append(rhsCalls, order.early...)
		plan.operand(i, &n.Rhs[i], order, s.affected(&writes, n.Rhs[i]))
		if i+1 < len(n.Lhs) {
			s.record(&writes, n, dst)
		}
	}
	plan.calls = append(plan.calls, rhsCalls...)
	return plan, true
}

// Walk sets HasDefer as it encounters defers. Index the original
// statements once, and only for functions that assign to a result
// before another destination.
func (s *storePlanner) deferred(stmt *ir.AssignListStmt) bool {
	if s.afterDefer == nil {
		s.afterDefer = make(map[*ir.AssignListStmt]bool)
		seen := false
		ir.Visit(s.fn, func(n ir.Node) {
			if n.Op() == ir.ODEFER {
				seen = true
			}
			if as, ok := n.(*ir.AssignListStmt); ok && seen {
				s.afterDefer[as] = true
			}
		})
	}
	return s.afterDefer[stmt]
}

func (s *storePlanner) record(writes *ir.AssignmentWrites, stmt *ir.AssignListStmt, dst *ir.Name) {
	result := dst != nil && dst.Class == ir.PPARAMOUT && s.deferred(stmt)
	if shared, ok := s.captures[dst]; ok && !result {
		writes.RecordLocal(dst, shared)
	} else {
		writes.Record(dst, result)
	}
}

// Apply walk.ascompatee's alias rules to the expression as it will
// appear after ordering. Calls, len and cap already have private result
// slots at that point. Their arguments cannot make a later load alias.
func (s *storePlanner) affected(writes *ir.AssignmentWrites, v ir.Node) bool {
	var affected func(ir.Node) bool
	affected = func(n ir.Node) bool {
		switch n.Op() {
		case ir.ONAME:
			x := n.(*ir.Name)
			if shared, ok := s.captures[x]; ok {
				return writes.AffectsLocal(x, shared)
			}
		case ir.OCALLFUNC, ir.OLEN, ir.OCAP:
			return false
		}
		return writes.Affects(n) || ir.DoChildren(n, affected)
	}
	return affected(v)
}
