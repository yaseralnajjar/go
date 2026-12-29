// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Go orders calls and argument initializers before ordinary arithmetic
// and indexing. For f(42 / *p, new(step(p))) even the zero check must
// see the value left by step. Keep the IR untouched until the order is
// known, so a barrier can discard an incomplete plan.
type operandOrder struct {
	early, late []*ir.Node
	calls       *[]*ir.CallExpr // when non-nil, expand and record scalar calls inside arguments and branches
	records     recordMethods   // methods expanded into statements
	indirect    bool            // a guard depends on a load or another checked operation
	conditional bool            // a branch contains a call or check
	moves       ir.NameSet      // sources consumed by simultaneous pointer stores
	loads       []*ir.Node      // scalar reads of those sources after all calls
}

// Reuse the statement guards for each potentially trapping operation.
// A divisor, count or index that the guard cannot safely repeat needs
// its own snapshot unless a child operation already produced one.
func (o *operandOrder) guard(slot, operand *ir.Node) {
	o.snapshot(operand)
	o.late = append(o.late, slot)
}

func (o *operandOrder) snapshot(operand *ir.Node) {
	if directTarget(*operand) != nil || stableOffset(*operand) {
		return
	}
	o.indirect = true
	if len(o.late) == 0 || o.late[len(o.late)-1] != operand {
		o.late = append(o.late, operand)
	}
}

// fieldBase strips direct field selections. An initializer on the path
// can introduce ordering constraints of its own.
func fieldBase(x ir.Node) ir.Node {
	for len(x.Init()) == 0 {
		if x.Op() != ir.ODOT {
			return x
		}
		x = x.(*ir.SelectorExpr).X
	}
	return nil
}

func (o *operandOrder) collect(slot *ir.Node) bool {
	v := *slot
	if v == nil || v.Type() == nil || len(v.Init()) != 0 {
		return false
	}
	switch v.Op() {
	case ir.ONAME, ir.OLITERAL, ir.ONIL:
		return true
	case ir.ODOT:
		// Direct field reads from a named value cannot call or fault.
		// Keep the selection intact for the assignment alias check.
		x := fieldBase(v)
		return x != nil && x.Op() == ir.ONAME && scalar(v.Type())
	case ir.OADDR:
		return v.(*ir.AddrExpr).X.Op() == ir.ONAME
	case ir.OLEN, ir.OCAP:
		return stableOffset(v)
	case ir.ODEREF:
		x, ok := v.(*ir.StarExpr).X.(*ir.Name)
		if !ok {
			// Reads through owned elements still need the independent
			// proof of a live, non-nil slot at a valid index.
			var sites expressionFaults
			return sites.collect(v) && len(sites) == 0
		}
		if x.Op() != ir.ONAME || !scalar(v.Type()) || !pointer(x.Type()) {
			return false
		}
		if zeroSlot(x) != nil {
			o.late = append(o.late, slot)
		}
		if o.moves.Has(x) {
			o.loads = append(o.loads, slot)
		}
		return true
	case ir.OANDAND, ir.OOROR:
		// Like walk.order, evaluate a logical operand at its position
		// among calls. Its two sides must never join the surrounding
		// lists of unconditional calls, loads or guards.
		n := v.(*ir.LogicalExpr)
		branch := operandOrder{calls: o.calls, records: o.records}
		if !branch.collect(&n.X) || !branch.collect(&n.Y) {
			return false
		}
		if len(branch.early) != 0 || len(branch.late) != 0 {
			o.conditional = true
		}
		o.early = append(o.early, slot)
		return true
	case ir.OCALLFUNC:
		c := v.(*ir.CallExpr)
		if directTarget(c) == nil && !o.records.operand(c) || c.GoDefer || c.DeferAt != nil || !plainResult(c.Type()) {
			return false
		}
		if o.calls != nil {
			if !scalar(c.Type()) || c.IsDDD || c.Reshape || len(c.Fun.Init()) != 0 || !o.arguments(c) {
				return false
			}
			*o.calls = append(*o.calls, c)
		}
		o.early = append(o.early, slot)
		return true
	case ir.OEQ, ir.ONE:
		if o.records != nil {
			if call := o.records.errorOperand(slot); call != nil {
				*o.calls = append(*o.calls, (*call).(*ir.CallExpr))
				o.early = append(o.early, call)
				return true
			}
		}
	case ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH:
		n := v.(*ir.BinaryExpr)
		if !o.collect(&n.X) || !o.collect(&n.Y) {
			return false
		}
		if n.X.Type().IsInteger() && integerTrap(n.Op(), n.Y) {
			o.guard(slot, &n.Y)
		}
		return true
	case ir.OINDEX:
		n := v.(*ir.IndexExpr)
		if !o.index(n) {
			return false
		}
		if n.X.Type().IsArray() && n.Index.Op() == ir.OLITERAL {
			return true // typechecked constant subscript
		}
		o.guard(slot, &n.Index)
		return true
	}
	return scalar(v.Type()) && eagerOperands(v, o.collect)
}

// An index used as a destination has the same operands as a read,
// but its bounds check belongs to the store. Only a named base can
// remain in place while calls in the subscript and value are staged.
func (o *operandOrder) index(n *ir.IndexExpr) bool {
	if n.Op() != ir.OINDEX || len(n.Init()) != 0 || !scalar(n.Type()) || n.RType != nil || len(n.X.Init()) != 0 {
		return false
	}
	base := n.X
	if deref, ok := base.(*ir.StarExpr); ok && deref.Op() == ir.ODEREF && base.Type().IsArray() {
		base = deref.X
	}
	return base.Op() == ir.ONAME && (n.X.Type().IsArray() || view(n.X.Type()) || n.X.Type().IsString()) && o.collect(&n.Index)
}

// A slice and its measured length or capacity have the same ordering
// point. Keep len or cap on the saved header, as in walk.order.
func sliceOperand(slot *ir.Node) *ir.Node {
	v := *slot
	if v == nil || len(v.Init()) != 0 {
		return nil
	}
	if n, ok := v.(*ir.UnaryExpr); ok && (n.Op() == ir.OLEN || n.Op() == ir.OCAP) {
		slot = &n.X
	}
	if _, ok := (*slot).(*ir.SliceExpr); ok {
		return slot
	}
	return nil
}

// In f(a[:i], step(&i)), even a failed slice check precedes step.
// Ordinary division and indexing wait until after the calls. If an
// argument is outside this model, discard the entire plan.
func orderedArguments(call *ir.CallExpr) []*ir.Node {
	var o operandOrder
	var slices, effects bool
	for i := range call.Args {
		slot := &call.Args[i]
		if arg := sliceOperand(slot); arg != nil {
			if !o.bounds((*arg).(*ir.SliceExpr)) {
				return nil
			}
			o.early = append(o.early, arg)
			slices = true
			continue
		}
		before := len(o.early)
		if !o.collect(slot) {
			return nil
		}
		if len(o.early) != before {
			effects = true
		}
	}
	if slices {
		// Preserve statically bounded slices for range proofs.
		if !effects && !o.indirect {
			return nil
		}
	} else if call.Op() == ir.OCALLFUNC || !o.needsStaging() {
		// tempOperands also handles new(value) in direct calls.
		return nil
	}
	return append(o.early, o.late...)
}

func (o *operandOrder) bounds(s *ir.SliceExpr) bool {
	if !guardableSlice(s) {
		return false
	}
	for _, slot := range []*ir.Node{&s.Low, &s.High, &s.Max} {
		if *slot == nil {
			continue
		}
		if !stableOffset(*slot) {
			o.indirect = true
		}
		if !o.bound(slot) {
			return false
		}
	}
	return true
}

// Match walk.cheapExpr. Names, constants and their lengths or capacities
// remain on the slice. Finish every other bound before the next one.
func (o *operandOrder) bound(slot *ir.Node) bool {
	v := *slot
	if len(v.Init()) != 0 || !v.Type().IsInteger() {
		return false
	}
	switch v.Op() {
	case ir.ONAME, ir.OLITERAL:
		return true
	case ir.OLEN, ir.OCAP:
		return stableOffset(v)
	}
	var inner operandOrder
	if !inner.collect(slot) {
		return false
	}
	o.finish(inner, slot)
	return true
}

func (o *operandOrder) finish(inner operandOrder, slot *ir.Node) {
	o.early = append(o.early, inner.early...)
	o.early = append(o.early, inner.late...)
	if len(o.early) == 0 || o.early[len(o.early)-1] != slot {
		o.early = append(o.early, slot)
	}
}

// Put calls and guards in the statement list before unwind planning.
// Never move an operand ahead of an executable initializer, or evaluate
// a conditional operand on a path that would have skipped it.
func stageOperands(fn *ir.Func, stmt ir.Node) ir.Nodes {
	for _, init := range stmt.Init() {
		if init.Op() != ir.ODCL || len(init.Init()) != 0 {
			return nil
		}
	}
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if idx, ok := n.X.(*ir.IndexExpr); ok {
			return stageIndexedStore(fn, idx, &n.Y, ir.OXXX, stmt)
		}
		if n.X != nil && n.X.Op() == ir.ONAME && len(n.X.Init()) == 0 {
			// A replacement becomes a fresh declaration only when the
			// slice store is staged. Order its sizes here, before the
			// old allocation can be retired.
			m, _ := n.Y.(*ir.MakeExpr)
			if m == nil {
				m = assignedMake(n)
			}
			if m != nil {
				if slots := sizeOperands(m); len(slots) != 0 {
					return append(stageSlots(fn, slots, nil), stmt)
				}
			}
			if slot := sliceOperand(&n.Y); slot != nil {
				var o operandOrder
				if o.bounds((*slot).(*ir.SliceExpr)) && o.indirect {
					return append(stageSlots(fn, o.early, nil), stmt)
				}
			}
		}
	case *ir.AssignOpStmt:
		if idx, ok := n.X.(*ir.IndexExpr); ok {
			return stageIndexedStore(fn, idx, &n.Y, n.AsOp, stmt)
		}
	}
	var split bool
	if root := logicalTerms(stmt, func(slot *ir.Node) {
		var order operandOrder
		if order.collect(slot) && order.needsStaging() {
			split = true
		}
	}); root != nil {
		if !split {
			return nil
		}
		// rewriteStatements visits the new branches. Handle the first
		// operand here because it belongs to the list being rewritten.
		body := splitLogical(fn, root)
		if first := stageOperands(fn, body[0]); len(first) != 0 {
			body = append(first, body[1:]...)
		}
		return append(body, stmt)
	}
	if call, ok := stmt.(*ir.CallExpr); ok && eagerCall(call) {
		if slots := orderedArguments(call); len(slots) != 0 {
			return append(stageSlots(fn, slots, nil), stmt)
		}
	}
	var slots []*ir.Node
	if directTarget(stmt) != nil {
		slots = tempOperands(fn, stmt)
	} else if slot := valueOperand(stmt); slot != nil && directTarget(*slot) != nil {
		slots = tempOperands(fn, *slot)
	} else {
		slots = scalarOperandsInOrder(stmt)
	}
	if len(slots) == 0 {
		return nil
	}
	return append(stageSlots(fn, slots, nil), stmt)
}

// A group of pure checks with repeatable operands can use the existing
// combined guard. Keep that form for range proofs and loop optimizations.
func (o *operandOrder) needsStaging() bool {
	return o.indirect || o.conditional || len(o.early) != 0 && len(o.late) != 0
}

// A parallel assignment evaluates all calls before the first ordinary
// load or arithmetic check. storePlanner handles assignments that need
// separate stores on either side of a check.
func scalarOperandsInOrder(stmt ir.Node) []*ir.Node {
	var order operandOrder
	if !order.collectScalarStatement(stmt) {
		return nil
	}
	if n, ok := stmt.(*ir.AssignOpStmt); ok && integerTrap(n.AsOp, n.Y) {
		order.snapshot(&n.Y)
	} else if !order.needsStaging() {
		return nil
	}
	return append(order.early, order.late...)
}

// Selecting inline fields of a named value evaluates no calls, bounds
// checks or dereferences. Keep the read and store at the original
// assignment, after evaluating the right-hand calls.
func directDestination(n ir.Node) bool {
	for n != nil && len(n.Init()) == 0 {
		switch n.Op() {
		case ir.ONAME:
			return true
		case ir.ODOT:
			n = n.(*ir.SelectorExpr).X
		default:
			return false
		}
	}
	return false
}

func (order *operandOrder) collectScalarStatement(stmt ir.Node) bool {
	collect := func(slot *ir.Node) bool {
		v := *slot
		return v != nil && v.Type() != nil && scalar(v.Type()) && order.collect(slot)
	}
	var values ir.Nodes
	switch n := stmt.(type) {
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) {
			return false
		}
		for _, x := range n.Lhs {
			if !directDestination(x) {
				return false
			}
		}
		values = n.Rhs
	case *ir.ReturnStmt:
		values = n.Results
	case *ir.AssignStmt:
		return directDestination(n.X) && collect(&n.Y)
	case *ir.AssignOpStmt:
		if !directDestination(n.X) || !n.X.Type().IsInteger() || !collect(&n.Y) {
			return false
		}
	default:
		if slot := testOperand(stmt); slot == nil || !collect(slot) {
			return false
		}
	}
	for i := range values {
		if !collect(&values[i]) {
			return false
		}
	}
	return true
}

func (o *operandOrder) arguments(call *ir.CallExpr) bool {
	for i := range call.Args {
		if !o.collect(&call.Args[i]) {
			return false
		}
	}
	return true
}

// Finish each call's own arguments before its result. Failure skips all
// remaining operations, including any write to the original destination.
func stageSlots(fn *ir.Func, slots []*ir.Node, staged ir.Nodes) ir.Nodes {
	for _, slot := range slots {
		rhs := *slot
		if nested := tempOperands(fn, rhs); len(nested) != 0 {
			staged = stageSlots(fn, nested, staged)
		}
		as := ir.NewAssignStmt(rhs.Pos(), nil, rhs)
		*slot = bindOwnerSlot(fn, as, rhs.Type())
		stmt := typecheck.Stmt(as)
		// Keep a short circuit intact for the bounds proof in
		// i < len(s) && s[i] == x. Only split it when a term needs
		// its own evaluation order, as for a standalone assignment.
		if rhs.Op() == ir.OANDAND || rhs.Op() == ir.OOROR {
			if body := stageOperands(fn, stmt); len(body) != 0 {
				staged = append(staged, body...)
				continue
			}
		}
		staged = append(staged, stmt)
	}
	return staged
}
