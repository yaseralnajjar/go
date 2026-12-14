// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// verifyReplacement interprets the emitted block independently of the
// checker's move and drop decisions. Each input name denotes its entry
// generation and each allocating expression denotes a distinct new one.
// Copies may temporarily share a generation, but each generation must end
// in exactly one destination or be released exactly once. A possibly empty
// input may only be saved and conditionally released, never transferred.
func (signals unwindPlan) verifyReplacement(source ir.Node, lhs, rhs, body ir.Nodes, retained *ir.Name, maybe map[ir.Node]bool) string {
	slots := make(map[*ir.Name]ir.Node)
	live := make(map[ir.Node]bool)
	want := make(map[*ir.Name]ir.Node)
	for i, x := range lhs {
		p := x.(*ir.Name)
		if plainResult(p.Type()) {
			continue
		}
		if p.Defn != source {
			slots[p], live[p] = p, true
		}
		v := rhs[i]
		if maybe[v] {
			return "read of possibly empty slot"
		}
		if q, ok := v.(*ir.Name); ok {
			slots[q] = q
		}
		live[v] = true
		want[p] = v
	}

	var eval, store int
	for _, stmt := range body {
		if len(stmt.Init()) != 0 {
			return "unexpected initializer"
		}
		if b, ok := stmt.(*ir.BlockStmt); ok {
			if eval >= len(rhs) {
				return "unexpected guard after evaluation"
			}
			var failed ir.Node
			value := signals.checkedValue(b)
			if value != nil {
				if len(value.Lhs) != 2 || !plainResult(lhs[eval].Type()) || value.Rhs[0] != rhs[eval] || value.Lhs[0].Type() != lhs[eval].Type() ||
					slots[value.Lhs[0].(*ir.Name)] != nil || slots[value.Lhs[1].(*ir.Name)] != nil {
					return "changed guarded value evaluation"
				}
				failed = value.Lhs[0]
			} else if checkedAcquisition(b) {
				failed = b.List[0].(*ir.AssignStmt).X
			} else {
				return "missing failure check"
			}
			guard := b.List[1].(*ir.IfStmt)
			k := 0
			for i := eval - 1; i >= 0; i-- {
				if plainResult(lhs[i].Type()) || rhs[i].Op() == ir.ONAME {
					continue
				}
				if k >= len(guard.Body) {
					return "missing rollback"
				}
				free, ok := guard.Body[k].(*ir.CallExpr)
				if !ok || len(free.Args) != 2 {
					return "invalid rollback"
				}
				p, ok := free.Args[0].(*ir.Name)
				if !ok || slots[p] != rhs[i] || !staticFree(free, p, p.Type().Elem().Size()) {
					return "wrong rollback generation"
				}
				k++
			}
			// After rollback only the pre-assignment state is live.
			// Reject another release or any observation of a temporary
			// holding a failed result or an earlier operand.
			stmt = b.List[0]
			for _, op := range guard.Body[k:] {
				if ir.Any(op, func(n ir.Node) bool {
					x, ok := n.(*ir.Name)
					return ok && (x == failed || x.AutoTemp() && slots[x] != nil)
				}) {
					return "used temporary after rollback"
				}
			}
			if value != nil {
				slots[failed.(*ir.Name)] = rhs[eval]
				eval++
				continue
			}
		}
		var guard ir.Node
		if g, ok := stmt.(*ir.IfStmt); ok {
			test, ok := g.Cond.(*ir.BinaryExpr)
			if !ok || test.Op() != ir.ONE || len(test.Init()) != 0 || !ir.IsNil(test.Y) ||
				len(test.Y.Init()) != 0 || len(g.Body) != 1 || len(g.Else) != 0 || g.Body[0].Op() != ir.OCALLFUNC || len(g.Body[0].Init()) != 0 {
				return "invalid conditional release"
			}
			guard, stmt = test.X, g.Body[0]
		}
		switch n := stmt.(type) {
		case *ir.AssignStmt:
			p, ok := n.X.(*ir.Name)
			if !ok || n.Y == nil || !types.Identical(p.Type(), n.Y.Type()) {
				return "invalid slot"
			}
			if eval < len(rhs) {
				if !p.AutoTemp() || slots[p] != nil || signals.value(directTarget(n.Y)) || !replacementOperand(n.Y, rhs[eval]) {
					return "changed operand evaluation"
				}
				slots[p] = rhs[eval]
				eval++
				continue
			}
			if ir.IsNil(n.Y) {
				if p.AutoTemp() || want[p] != nil || slots[p] != p {
					return "unexpected clear"
				}
				delete(slots, p)
				continue
			}
			q, ok := n.Y.(*ir.Name)
			if plainResult(p.Type()) {
				if !ok || !q.AutoTemp() || store >= len(lhs) || lhs[store] != p || slots[q] != rhs[store] {
					return "changed value store"
				}
				store++
				continue
			}
			if !ok || !live[slots[q]] {
				return "read without a live generation"
			}
			if p.AutoTemp() {
				if slots[p] != nil {
					return "overwritten temporary"
				}
			} else {
				if store >= len(lhs) || lhs[store] != p || slots[q] != rhs[store] {
					return "changed store"
				}
				store++
			}
			slots[p] = slots[q]

		case *ir.CallExpr:
			if store != len(lhs) || len(n.Args) != 2 {
				return "early or malformed release"
			}
			p, ok := n.Args[0].(*ir.Name)
			if !ok || !p.AutoTemp() || !live[slots[p]] || !staticFree(n, p, p.Type().Elem().Size()) {
				return "invalid or repeated release"
			}
			if maybe[slots[p]] != (guard != nil) || guard != nil && guard != p {
				return "wrong conditional release"
			}
			delete(live, slots[p])

		default:
			return "unexpected operation"
		}
	}
	if eval != len(rhs) || store != len(lhs) {
		return "incomplete assignment"
	}
	// Only the entry generation of one unconditional store can be
	// retained. The saved slot must still own it after every release.
	if retained != nil {
		if len(lhs) != 1 || maybe[lhs[0]] || source.Op() != ir.OAS || !retained.AutoTemp() || slots[retained] != lhs[0] || !live[lhs[0]] {
			return "invalid retained generation"
		}
		delete(live, lhs[0])
	}
	for p, generation := range slots {
		if p.AutoTemp() {
			continue
		}
		if want[p] != generation || !live[generation] {
			return "invalid surviving owner"
		}
		delete(live, generation)
	}
	if len(live) != 0 {
		return "missing release"
	}
	return ""
}

// Operand evaluation must preserve the checked source expression. The
// sole substitution is lowering new(T) to a checked allocation of T.
func replacementOperand(got, want ir.Node) bool {
	if want.Op() != ir.ONEW {
		return got == want
	}
	call, ok := got.(*ir.CallExpr)
	if !ok || borrowRuntimeCall(call) != "ownershipAlloc" || len(call.Init()) != 0 ||
		len(call.Args) != 1 || !types.Identical(call.Type(), want.Type()) {
		return false
	}
	size := call.Args[0]
	bytes := want.Type().Elem().Size()
	return validOwnedBytes(bytes) && len(size.Init()) == 0 && size.Type().IsUintptr() && bound(size, -1) == bytes
}
