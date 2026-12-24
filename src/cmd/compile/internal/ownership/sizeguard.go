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

// Match buf = append(buf, make([]byte, n)...)[:len(buf)]. All three
// references must denote the same slice header. No other operation
// can run between extending the buffer and restoring its length.
func sliceReservation(stmt ir.Node, buf func(ir.Node) bool) *ir.MakeExpr {
	as, ok := stmt.(*ir.AssignStmt)
	if !ok || as.Def || len(as.Init()) != 0 || !buf(as.X) {
		return nil
	}
	cut, ok := as.Y.(*ir.SliceExpr)
	if !ok || cut.Op() != ir.OSLICE || len(cut.Init()) != 0 || cut.Low != nil || cut.Max != nil {
		return nil
	}
	length, ok := cut.High.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN || len(length.Init()) != 0 || !buf(length.X) {
		return nil
	}
	call, ok := cut.X.(*ir.CallExpr)
	if !ok || call.Op() != ir.OAPPEND || !call.IsDDD || len(call.Init()) != 0 || call.GoDefer || len(call.Args) != 2 || !buf(call.Args[0]) {
		return nil
	}
	m, ok := call.Args[1].(*ir.MakeExpr)
	if !ok || m.Op() != ir.OMAKESLICE || m.Cap != nil || len(m.Init()) != 0 || !types.Identical(m.Type(), as.X.Type()) {
		return nil
	}
	return m
}

// Split a reservation into an ordinary checked extension and a
// restoration. The private header cannot be observed between them.
// Evaluate a computed size once, before either store can take effect.
func splitReservation(fn *ir.Func, as *ir.AssignStmt) ir.Nodes {
	p, ok := as.X.(*ir.Name)
	if !ok || p.Curfn != fn || p.Class != ir.PAUTO || p.Addrtaken() || p.IsClosureVar() || !view(p.Type()) {
		return nil
	}
	m := sliceReservation(as, func(n ir.Node) bool { return n == p })
	if m == nil {
		return nil
	}
	cut := as.Y.(*ir.SliceExpr)
	pos := as.Pos()
	save := ir.NewAssignStmt(pos, nil, cut.High)
	old := bindOwnerSlot(fn, save, types.Types[types.TINT])
	grow := ir.NewAssignStmt(pos, p, cut.X)
	cut.X, cut.High = p, old
	cut.SetBounded(false)
	body := stageSlots(fn, sizeOperands(m), nil)
	body.Append(typecheck.Stmt(save), typecheck.Stmt(grow), as)
	return body
}

// Both a separate allocation and append(s, make([]T, n)...) evaluate
// the size before committing the destination. The latter never needs
// an intermediate backing array.
func assignedMake(as *ir.AssignStmt) *ir.MakeExpr {
	if as.Def {
		m, _ := as.Y.(*ir.MakeExpr)
		return m
	}
	call, ok := as.Y.(*ir.CallExpr)
	if !ok || as.X == nil || !call.IsDDD || !eagerAppend(as.X, call) {
		return nil
	}
	m, _ := call.Args[1].(*ir.MakeExpr)
	if m == nil || m.Cap != nil {
		return nil
	}
	return m
}

func (c *checker) extendZeros(as *ir.AssignStmt, dst *ir.Name, m *ir.MakeExpr) {
	if assignedMake(as) != m || m.Op() != ir.OMAKESLICE || len(m.Init()) != 0 || !types.Identical(dst.Type().Elem(), m.Type().Elem()) {
		reject(m, "slice extension requires make with a single length")
		return
	}
	n := m.Len
	// len of a live array of at least the same element width
	// supplies its own byte bound. The source need not be dst.
	if sizedSource(m) != nil {
		c.value(n)
		m.SetBounded(true)
		c.extend(dst, 0)
		return
	}
	if bound(n, -1) < 0 {
		if x, _ := variableSlice(m); x == nil {
			reject(m, "slice extension requires a stable int length")
			return
		}
	}
	c.value(n)
	size, guard, ok := c.checkSliceSize(as, m, n, n, c.handlesFault())
	if !ok {
		reject(n, "cannot prove a nonnegative, bounded slice extension")
		return
	}
	if guard != nil {
		if c.extensions == nil {
			c.extensions = make(map[*ir.AssignStmt]*ir.IfStmt)
		}
		c.extensions[as] = guard
	}
	m.SetBounded(true)
	c.extend(dst, size.length)
}

// A fresh allocation and an extension have the same byte limit.
// Use the native failure path when this frame can unwind. Otherwise
// require a static proof, including a guard on a checked count.
func (c *checker) checkSliceSize(as *ir.AssignStmt, m *ir.MakeExpr, n, k ir.Node, canGuard bool) (extent, *ir.IfStmt, bool) {
	if size, ok := c.allocationBounds(n, k, m.Type().Elem().Size()); ok {
		return size, nil, true
	}
	if !canGuard {
		return extent{}, nil, c.requireCountSize(as, m)
	}
	guard := c.sizeGuard(m, n, k)
	as.PtrInit().Append(guard)
	return extent{}, guard, true
}

// Include a possible size failure in call graph planning. At the
// declaration the checker can omit the guard if range facts suffice.
func sizeFault(stmt ir.Node) *ir.MakeExpr {
	as, ok := stmt.(*ir.AssignStmt)
	if !ok {
		return nil
	}
	m := assignedMake(as)
	if n, _ := variableSlice(m); n == nil {
		return nil
	}
	return m
}

// On the supported runtime maxOwnedBytes is runtime.maxAlloc. An
// unsigned comparison catches negative counts as well as overflow.
// Divide the byte limit to avoid overflow in the check itself.
func (c *checker) sizeGuard(m *ir.MakeExpr, n, k ir.Node) *ir.IfStmt {
	guard := ir.NewIfStmt(m.Pos(), invalidSize(m, n, k), c.unwind(m, guardedPanic(expressionFaults{m})), nil)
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

// A size check must be the last operation before the extension.
// takeFrameGuards may expose it to the frame audit as a sibling.
func verifyExtensionGuards(fn *ir.Func, guards map[*ir.AssignStmt]*ir.IfStmt) {
	if len(guards) == 0 {
		return
	}
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(body *ir.Nodes) {
			for i, stmt := range *body {
				as, _ := stmt.(*ir.AssignStmt)
				if g := guards[as]; g != nil && len(as.Init()) == 0 && i > 0 && (*body)[i-1] == g && verifiedSizeGuard(g, assignedMake(as)) {
					delete(guards, as)
				}
			}
		})
	})
	for as, guard := range guards {
		if init := as.Init(); len(init) == 0 || init[len(init)-1] != guard || !verifiedSizeGuard(guard, assignedMake(as)) {
			reject(as, "invalid slice extension guard")
		}
	}
}
