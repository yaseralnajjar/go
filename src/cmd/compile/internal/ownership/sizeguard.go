// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Materialize computed sizes just once. As for ordinary arguments,
// a call in the capacity can change a load in the length. Finish the
// calls before any ordinary loads, divisions or index checks.
func sizeOperands(m *ir.MakeExpr) []*ir.Node {
	if m.Op() != ir.OMAKESLICE || len(m.Init()) != 0 || !view(m.Type()) || !appendElement(m.Type().Elem()) || ownedMake(m) {
		return nil
	}
	var order operandOrder
	var reads []*ir.Node
	for _, slot := range []*ir.Node{&m.Len, &m.Cap} {
		v := *slot
		if v == nil || v.Op() == ir.OLITERAL && len(v.Init()) == 0 {
			continue
		}
		if v.Type() != types.Types[types.TINT] || !order.collect(slot) {
			return nil
		}
		if directTarget(v) == nil && (len(order.late) == 0 || order.late[len(order.late)-1] != slot) {
			reads = append(reads, slot)
		}
	}
	return append(append(order.early, order.late...), reads...)
}

// Include a possible size failure in call graph planning. At the
// declaration the checker can omit the guard if range facts suffice.
func sizeFault(stmt ir.Node) *ir.MakeExpr {
	as, ok := stmt.(*ir.AssignStmt)
	if !ok || !as.Def {
		return nil
	}
	m, _ := as.Y.(*ir.MakeExpr)
	if n, _ := variableSlice(m); n == nil {
		return nil
	}
	return m
}

// On the supported runtime maxOwnedBytes is runtime.maxAlloc. An
// unsigned comparison catches negative counts as well as overflow.
// Divide the byte limit to avoid overflow in the check itself.
func (c *checker) sizeGuard(m *ir.MakeExpr, n, k ir.Node) *ir.IfStmt {
	guard := ir.NewIfStmt(m.Pos(), invalidSize(m, n, k), c.unwind(m), nil)
	return typecheck.Stmt(guard).(*ir.IfStmt)
}

func invalidSize(m *ir.MakeExpr, n, k ir.Node) ir.Node {
	pos := m.Pos()
	word := types.Types[types.TUINT64]
	unsigned := func(x ir.Node) ir.Node { return typecheck.Conv(x, word) }
	limit := ir.NewBasicLit(pos, word, constant.MakeInt64(maxOwnedBytes/m.Type().Elem().Size()))
	var bad ir.Node = ir.NewBinaryExpr(pos, ir.OGT, unsigned(k), limit)
	if n != k {
		short := ir.NewBinaryExpr(pos, ir.OGT, unsigned(n), unsigned(k))
		bad = ir.NewLogicalExpr(pos, ir.OOROR, bad, short)
	}
	return bad
}

// Check both comparisons independently of the lowering. The frame walk
// checks adjacency and accounts for the live allocations on both edges.
func verifiedSizeGuard(g *ir.IfStmt, m *ir.MakeExpr) bool {
	n, k := variableSlice(m)
	if n == nil || g == nil || len(g.Init()) != 0 || len(g.Else) != 0 || len(g.Body) == 0 || g.Body[len(g.Body)-1].Op() != ir.ORETURN {
		return false
	}
	matches := func(v, x ir.Node) bool {
		if len(v.Init()) != 0 || v.Type() != types.Types[types.TUINT64] {
			return false
		}
		if v.Op() == ir.OLITERAL {
			return x.Op() == ir.OLITERAL && bound(v, -1) == bound(x, -1)
		}
		conv, ok := v.(*ir.ConvExpr)
		return ok && (v.Op() == ir.OCONV || v.Op() == ir.OCONVNOP) && conv.X == x
	}
	test := g.Cond
	if n != k {
		pair, ok := test.(*ir.LogicalExpr)
		if !ok || pair.Op() != ir.OOROR || len(pair.Init()) != 0 {
			return false
		}
		short, ok := pair.Y.(*ir.BinaryExpr)
		if !ok || short.Op() != ir.OGT || len(short.Init()) != 0 || !matches(short.X, n) || !matches(short.Y, k) {
			return false
		}
		test = pair.X
	}
	bytes, ok := test.(*ir.BinaryExpr)
	return ok && bytes.Op() == ir.OGT && len(bytes.Init()) == 0 && matches(bytes.X, k) &&
		len(bytes.Y.Init()) == 0 && bytes.Y.Type() == types.Types[types.TUINT64] && bound(bytes.Y, -1) == maxOwnedBytes/m.Type().Elem().Size()
}
