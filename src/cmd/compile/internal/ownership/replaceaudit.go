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
// in exactly one destination or be released exactly once.
func verifyReplacement(source ir.Node, lhs, rhs, body ir.Nodes) string {
	slots := make(map[*ir.Name]ir.Node)
	live := make(map[ir.Node]bool)
	want := make(map[*ir.Name]ir.Node)
	for i, x := range lhs {
		p := x.(*ir.Name)
		if p.Defn != source {
			slots[p], live[p] = p, true
		}
		v := rhs[i]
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
		switch n := stmt.(type) {
		case *ir.AssignStmt:
			p, ok := n.X.(*ir.Name)
			if !ok || n.Y == nil || !types.Identical(p.Type(), n.Y.Type()) {
				return "invalid slot"
			}
			if eval < len(rhs) {
				if !p.AutoTemp() || slots[p] != nil || !replacementOperand(n.Y, rhs[eval]) {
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
			delete(live, slots[p])

		default:
			return "unexpected operation"
		}
	}
	if eval != len(rhs) || store != len(lhs) {
		return "incomplete assignment"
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
