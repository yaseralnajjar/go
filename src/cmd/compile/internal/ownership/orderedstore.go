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

// A parallel store has two phases. Evaluate calls and save the scalar
// operands first. Commit each destination separately in source order.
// In a[0], a[i] = 5, 6, an invalid i must leave a[0] equal to 5.
func stageParallelStores(fn *ir.Func, n *ir.AssignListStmt) ir.Nodes {
	slots, ok := parallelStoreOperands(n)
	if !ok {
		return nil
	}
	body := stageSlots(fn, slots, nil)
	for i, dst := range n.Lhs {
		as := ir.NewAssignStmt(n.Pos(), dst, n.Rhs[i])
		body = append(body, typecheck.Stmt(as))
	}
	return body
}

// Do not change the IR until every destination and operand is known.
// In particular, a parallel assignment of owners has a different
// rollback protocol, even if only one destination owns its value.
func parallelStoreOperands(n *ir.AssignListStmt) ([]*ir.Node, bool) {
	if n.Op() != ir.OAS2 || n.Def || len(n.Init()) != 0 || len(n.Lhs) != len(n.Rhs) {
		return nil, false
	}
	var order operandOrder
	var written ir.NameSet
	var saved []*ir.Node
	indexed := false
	for _, x := range n.Lhs {
		switch dst := x.(type) {
		case *ir.Name:
			if !ir.IsBlank(dst) {
				if !scalar(dst.Type()) {
					return nil, false
				}
				written.Add(dst)
			}
		case *ir.IndexExpr:
			if !order.index(dst) || len(order.late) != 0 {
				return nil, false
			}
			indexed = true
			// Keep range and mask proofs visible for unchanged indices.
			if directTarget(dst.Index) == nil && !unchangedIndex(dst.Index, written) {
				saved = append(saved, &dst.Index)
			}
		default:
			return nil, false
		}
	}
	if !indexed {
		return nil, false
	}
	// walk.ascompatee saves a later indexed read before any earlier
	// indirect store or assignment to the same array. Other failing
	// operands may run after an earlier store. Never hoist those.
	var arrays ir.NameSet
	indirect := false
	for i, y := range n.Rhs {
		before := len(order.late)
		if y.Type() == nil || !scalar(y.Type()) || !order.collect(&n.Rhs[i]) {
			return nil, false
		}
		if len(order.late) != before && i != 0 {
			read, ok := y.(*ir.IndexExpr)
			if !ok {
				return nil, false
			}
			base, _ := read.X.(*ir.Name)
			if !indirect && !arrays.Has(base) {
				return nil, false
			}
		}
		if y.Op() != ir.OLITERAL && directTarget(y) == nil && (len(order.late) == before || order.late[len(order.late)-1] != &n.Rhs[i]) {
			saved = append(saved, &n.Rhs[i])
		}
		if dst, ok := n.Lhs[i].(*ir.IndexExpr); ok {
			if name, ok := dst.X.(*ir.Name); ok && name.Type().IsArray() {
				arrays.Add(name)
			} else {
				indirect = true
			}
		}
	}
	return append(append(order.early, order.late...), saved...), true
}

// A scalar store through an alias cannot change an unaddressed local.
// All calls have already run when the saved indices are evaluated.
func unchangedIndex(v ir.Node, written ir.NameSet) bool {
	return stableOffset(v) && !ir.Any(v, func(node ir.Node) bool {
		x, ok := node.(*ir.Name)
		return ok && (x.Class != ir.PAUTO && x.Class != ir.PPARAM && x.Class != ir.PPARAMOUT || x.Addrtaken() || written.Has(x))
	})
}
