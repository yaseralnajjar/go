// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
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
	tuple        bool         // a single call supplies all the values
	at           [][]*ir.Node // checks local to each store
	decls        map[*ir.Name]*ir.Decl
}

type storePlanner struct {
	fn         *ir.Func
	afterDefer map[*ir.AssignListStmt]bool
	captures   map[*ir.Name]bool
	slots      *ownerSlotPlan
	factories  []*ir.CallExpr
}

// A short declaration can also replace existing variables. Check the
// entire initializer list before moving any declaration to its store.
// No other initializer may be reordered or discarded.
func (s *storePlanner) newPlan(n *ir.AssignListStmt) (storePlan, bool) {
	if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) {
		return storePlan{}, false
	}
	p := storePlan{at: make([][]*ir.Node, len(n.Lhs))}
	init := n.Init()
	if !n.Def {
		return p, len(init) == 0
	}
	p.decls = make(map[*ir.Name]*ir.Decl, len(init))
	for _, lhs := range n.Lhs {
		x, ok := lhs.(*ir.Name)
		if !ok {
			return storePlan{}, false
		}
		if x.Defn != n {
			continue
		}
		if len(init) == 0 || x.Class != ir.PAUTO || !sourceName(s.fn, x) {
			return storePlan{}, false
		}
		d, ok := init[0].(*ir.Decl)
		if !ok || d.Op() != ir.ODCL || d.X != x || len(d.Init()) != 0 || p.decls[x] != nil {
			return storePlan{}, false
		}
		p.decls[x] = d
		init = init[1:]
	}
	return p, len(init) == 0 && len(p.decls) != 0
}

func (p *storePlan) declare(as ir.Stmt, x *ir.Name) bool {
	d := p.decls[x]
	if d == nil {
		return false
	}
	x.Defn = as
	as.PtrInit().Append(d)
	return true
}

// These are the values accepted by scalarAssignment. An aggregate
// copy or a string literal can be a sibling of a checked expression.
func copyableStore(x ir.Node) bool {
	t := x.Type()
	return t != nil && (copyResult(t) || EmptyStruct(t))
}

func (s *storePlanner) stage(n *ir.AssignListStmt) ir.Nodes {
	plan, ok := s.operands(n)
	if !ok {
		return nil
	}
	body := stageSlots(s.fn, plan.calls, nil)
	if plan.tuple {
		// Keep the call and its result temporaries together so the
		// ordinary call checker can put the failure edge before any
		// destination is written. The call may itself change an index.
		as := ir.NewAssignListStmt(n.Pos(), ir.OAS2, nil, n.Rhs)
		as.Def = true
		for _, v := range n.Rhs {
			as.Lhs.Append(declareOwnerSlot(s.fn, as, v.Type()))
		}
		body.Append(typecheck.Stmt(as))
		n.Rhs = as.Lhs
	}
	body = stageSlots(s.fn, plan.saved, body)
	for i := range n.Lhs {
		body = plan.store(s.fn, n, i, body)
	}
	return body
}

func (p *storePlan) store(fn *ir.Func, n *ir.AssignListStmt, i int, body ir.Nodes) ir.Nodes {
	body = stageSlots(fn, p.at[i], body)
	as := ir.NewAssignStmt(n.Pos(), n.Lhs[i], n.Rhs[i])
	if dst, ok := as.X.(*ir.Name); ok {
		as.Def = p.declare(as, dst)
	}
	return append(body, typecheck.Stmt(as))
}

// Affected operands are saved in full. Otherwise the calls have already
// run and only the intermediate checks need their own statements.
func (p *storePlan) operand(i int, slot *ir.Node, order operandOrder, save bool) {
	if (*slot).Op() == ir.OLITERAL || len(order.early) != 0 && order.early[len(order.early)-1] == slot {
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
	plan, ok := s.newPlan(n)
	if !ok {
		return storePlan{}, false
	}
	plan.tuple = !n.Def && len(n.Rhs) > 1 && resultCallInit(n.Rhs[0]) != nil
	var split, replaced bool
	var rhsCalls []*ir.Node
	var writes ir.AssignmentWrites
	for i, x := range n.Lhs {
		dst, ok := s.destination(&plan, &writes, i, x)
		if !ok {
			return storePlan{}, false
		}
		split = split || x.Op() != ir.ONAME
		if plan.tuple {
			// Only pointer-free copies may pass through the extra slots.
			// Keep owner transfers, views and conversions on their own paths.
			t := n.Rhs[i].Type()
			if t == nil || !plainResult(t) || !ir.IsBlank(x) && !types.Identical(x.Type(), t) {
				return storePlan{}, false
			}
		} else {
			var order operandOrder
			if !copyableStore(n.Rhs[i]) || !order.collect(&n.Rhs[i]) {
				return storePlan{}, false
			}
			rhsCalls = append(rhsCalls, order.early...)
			save := s.affected(&writes, n.Rhs[i])
			// Even a named store may be visible to a recovering defer.
			// Keep the combined guards when no such store can intervene.
			if replaced && !save && len(order.late) != 0 {
				split = true
			}
			plan.operand(i, &n.Rhs[i], order, save)
			if dst != nil && !ir.IsBlank(dst) && dst.Defn != n {
				replaced = true
			}
		}
		if i+1 < len(n.Lhs) {
			s.record(&writes, n, dst)
		}
	}
	plan.calls = append(plan.calls, rhsCalls...)
	return plan, split
}

// destination plans any operands and reports the variable written by
// the store. A nil variable denotes an indirect write to memory.
func (s *storePlanner) destination(p *storePlan, writes *ir.AssignmentWrites, i int, x ir.Node) (*ir.Name, bool) {
	switch x := x.(type) {
	case *ir.Name:
		return x, ir.IsBlank(x) || copyableStore(x)
	case *ir.IndexExpr:
		var order operandOrder
		if !order.index(x) {
			return nil, false
		}
		order.snapshot(&x.Index)
		p.calls = append(p.calls, order.early...)
		p.operand(i, &x.Index, order, s.affected(writes, x.Index))
		root, _ := ir.OuterValue(x).(*ir.Name)
		return root, true
	}

	// A pointer-free tuple cannot replace the pointer underneath
	// a field path or dereference. Require a stable, named base.
	if !p.tuple {
		return nil, false
	}
	for x.Op() == ir.ODOT && len(x.Init()) == 0 {
		x = x.(*ir.SelectorExpr).X
	}
	if len(x.Init()) != 0 {
		return nil, false
	}
	switch x.Op() {
	case ir.ONAME:
		return x.(*ir.Name), true
	case ir.ODOTPTR:
		x = x.(*ir.SelectorExpr).X
	case ir.ODEREF:
		x = x.(*ir.StarExpr).X
	default:
		return nil, false
	}
	return nil, x.Op() == ir.ONAME && len(x.Init()) == 0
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
// appear after ordering. Calls, logical expressions, len and cap have result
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
		case ir.OCALLFUNC, ir.OANDAND, ir.OOROR, ir.OLEN, ir.OCAP:
			return false
		}
		return writes.Affects(n) || ir.DoChildren(n, affected)
	}
	return affected(v)
}

// Initializers execute once and a loop post also executes on continue.
// Keep their stores at those exact points. A short declaration in a
// header introduces new variables in the implicit block. Leave those
// declarations intact for loop variable capture analysis.
func (s *storePlanner) header(stmt ir.Node) {
	switch stmt.Op() {
	case ir.OIF, ir.OSWITCH, ir.OFOR:
	default:
		return
	}
	lower := func(n ir.Node) ir.Node {
		as, ok := n.(*ir.AssignListStmt)
		if !ok || as.Def {
			return n
		}
		if body := s.stage(as); len(body) != 0 {
			return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body))
		}
		return n
	}
	for i, init := range stmt.Init() {
		stmt.Init()[i] = lower(init)
	}
	if loop, ok := stmt.(*ir.ForStmt); ok && loop.Post != nil {
		loop.Post = lower(loop.Post)
	}
}
