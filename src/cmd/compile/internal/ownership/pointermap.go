// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"slices"
)

// A map or slice takes ownership only after the RHS succeeds. The runtime then
// installs the new payload and releases the displaced one. An existing
// local keeps its guarded drop on paths that bypass the transfer.
func (c *checker) storeEntry(n *ir.AssignStmt, idx *ir.IndexExpr, direct bool) ir.Node {
	if !direct || c.frame != nil || len(n.Init()) != 0 || len(n.Y.Init()) != 0 || !types.Identical(idx.Type(), n.Y.Type()) {
		reject(n, "owned entry requires a direct transfer of a matching pointer")
		return n
	}
	pos := n.Pos()
	store := func() ir.Node {
		if idx.Op() == ir.OINDEXMAP {
			return n
		}
		t := idx.Type()
		index := typecheck.Conv(idx.Index, types.Types[types.TINT])
		return typecheck.Call(pos, typecheck.LookupRuntime("ownershipReplacePointer", t, t),
			ir.Nodes{idx.X, index, n.Y, ir.NewUintptr(pos, t.Elem().Size())}, false)
	}
	if p, ok := n.Y.(*ir.Name); ok {
		if p.Curfn != c.fn || p.Class != ir.PAUTO || p.Addrtaken() || p.IsClosureVar() || c.dropSlot(p) != p {
			reject(n, "entry transfer requires a local owner")
			return n
		}
		if _, slot, ok := c.move(n, p); !ok {
			return n
		} else if slot < 0 {
			if reusePointerElement(idx) {
				dst := ir.NewStarExpr(pos, idx)
				src := ir.NewStarExpr(pos, p)
				return typecheck.Stmt(ir.NewAssignStmt(pos, dst, src))
			}
			reject(n, "entry transfer requires a heap owner")
			return n
		}
		c.guardDrop(p)
		clear := ir.NewAssignStmt(pos, p, ir.NewNilExpr(pos, p.Type()))
		return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{store(), clear}))
	}
	if reusePointerElement(idx) {
		if replacement := c.replaceElementValue(idx, n.Y); replacement != nil {
			return replacement
		}
	}
	var fresh bool
	if idx.Op() == ir.OINDEX {
		fresh = c.acquireElement(n.Y)
	} else {
		fresh = c.acquire(n.Y, true)
	}
	if !fresh {
		reject(n, "owned entry requires a fresh allocation or a local owner")
		return n
	}
	if n.Y.Op() == ir.ONEW {
		n.Y = heapNew(n.Y)
	} else if c.signals.owner(directTarget(n.Y)) {
		// A fallible factory needs its own result slot. Only move it ahead
		// of an index whose evaluation cannot fault or have side effects.
		if !stableEntryKey(c.fn, idx.Index) {
			reject(idx, "fallible entry acquisition requires a stable key")
			return n
		}
		tmp := typecheck.TempAt(pos, c.fn, n.Y.Type())
		as := typecheck.Stmt(ir.NewAssignStmt(pos, tmp, n.Y)).(*ir.AssignStmt)
		n.Y = tmp
		return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{c.guardAcquisition(as, nil), store()}))
	}
	return store()
}

func stableEntryKey(fn *ir.Func, key ir.Node) bool {
	if len(key.Init()) != 0 {
		return false
	}
	switch key.Op() {
	case ir.OLITERAL:
		return true
	case ir.OSTRUCTLIT, ir.OARRAYLIT:
		return constantElements(key)
	case ir.ONAME:
		x := key.(*ir.Name)
		return x.Curfn == fn && !x.Addrtaken() && !x.IsClosureVar()
	}
	return false
}

type entryLoan struct {
	value    *ir.Name
	index    *ir.IndexExpr
	tests    ir.Nodes // short-circuit operands dominated by a successful lookup
	inverted bool     // the else block holds the loan
}

// entryRead accepts the two private declarations "p := m[k]" and
// "p, ok := m[k]". For the second, unified IR stores the actual lookup
// in the first operand's initializer and copies both results to locals.
func entryRead(cond *ir.IfStmt) *entryLoan {
	if len(cond.Init()) != 1 || len(cond.Cond.Init()) != 0 {
		return nil
	}
	var l entryLoan
	guard := cond.Cond
	chain := guard.Op()
	for (chain == ir.OANDAND || chain == ir.OOROR) && guard.Op() == chain && len(guard.Init()) == 0 {
		next := guard.(*ir.LogicalExpr)
		l.tests.Append(next.Y)
		guard = next.X
	}
	if len(guard.Init()) != 0 {
		return nil
	}
	slices.Reverse(l.tests)
	init := cond.Init()[0]
	var value, lookup ir.Node
	switch as := init.(type) {
	case *ir.AssignStmt:
		test, ok := guard.(*ir.BinaryExpr)
		if !as.Def || !ok || test.Op() != ir.ONE && test.Op() != ir.OEQ || test.X != as.X || !ir.IsNil(test.Y) || len(test.Y.Init()) != 0 {
			return nil
		}
		l.inverted = test.Op() == ir.OEQ
		value, lookup = as.X, as.Y
	case *ir.AssignListStmt:
		if guard.Op() == ir.ONOT {
			l.inverted = true
			guard = guard.(*ir.UnaryExpr).X
		}
		if !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || len(as.Rhs) != 2 || guard != as.Lhs[1] {
			return nil
		}
		first, ok := as.Rhs[0].(*ir.ConvExpr)
		if !ok || first.Op() != ir.OCONVNOP || len(first.Init()) != 1 {
			return nil
		}
		read, ok := first.Init()[0].(*ir.AssignListStmt)
		if !ok || read.Op() != ir.OAS2MAPR || !read.Def || len(read.Lhs) != 2 || len(read.Rhs) != 1 ||
			first.X != read.Lhs[0] || as.Rhs[1] != read.Lhs[1] {
			return nil
		}
		for _, d := range read.Init() {
			if d.Op() != ir.ODCL || len(d.Init()) != 0 {
				return nil
			}
		}
		value, lookup = as.Lhs[0], read.Rhs[0]
	default:
		return nil
	}
	p, ok := value.(*ir.Name)
	if !ok || p.Class != ir.PAUTO || p.Defn != init || p.Addrtaken() || !pointer(p.Type()) {
		return nil
	}
	idx, ok := lookup.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEXMAP || !types.Identical(idx.Type(), p.Type()) {
		return nil
	}
	// Every following test must run only when the entry exists.
	// ok && pred(*p) and !ok || pred(*p) both meet that rule.
	if len(l.tests) != 0 && l.inverted != (chain == ir.OOROR) {
		return nil
	}
	l.value, l.index = p, idx
	return &l
}

// An entry borrow can end at its last scalar projection. projectedUses
// excludes addresses, captures and transfers, so no other reference can
// extend the loan. Reading the table length cannot invalidate an entry.
// Treat each control-flow statement as one unit, including loop backedges.
func entryConflict(uses ir.Nodes, entry *ir.Name, table ir.Node) ir.Node {
	live := false
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if length, ok := n.(*ir.UnaryExpr); ok && length.Op() == ir.OLEN && length.X == table && len(length.Init()) == 0 {
			return false
		}
		return n == table || ir.DoChildrenWithHidden(n, visit)
	}
	var mentions func(ir.Node) bool
	mentions = func(n ir.Node) bool { return n == entry || ir.DoChildrenWithHidden(n, mentions) }
	for _, stmt := range slices.Backward(uses) {
		live = live || mentions(stmt)
		if live && visit(stmt) {
			return stmt
		}
	}
	return nil
}

func (c *checker) borrowEntry(n *ir.IfStmt) bool {
	loan := entryRead(n)
	if loan == nil {
		return false
	}
	v, idx := loan.value, loan.index
	c.mapIndex(idx)
	for _, d := range n.Init()[0].Init() {
		if d.Op() != ir.ODCL || len(d.Init()) != 0 {
			reject(d, "unexpected initialization of map borrow")
			return true
		}
	}
	present, absent := n.Body, n.Else
	if loan.inverted {
		present, absent = absent, present
	}
	uses := append(loan.tests[:len(loan.tests):len(loan.tests)], present...)
	if !projectedUses(uses, map[*ir.Name]bool{v: true}, true) {
		reject(n, "map entry loan requires scalar projections")
		return true
	}
	if stmt := entryConflict(uses, v, idx.X); stmt != nil {
		reject(stmt, "cannot access the table while borrowing an entry")
		return true
	}
	for _, stmt := range absent {
		if ir.Any(stmt, func(x ir.Node) bool { return x == v || x.Op() == ir.OCLOSURE }) {
			reject(stmt, "absent map entry cannot be borrowed")
			return true
		}
	}
	c.live[v] = -1
	for _, test := range loan.tests {
		c.value(test)
	}
	c.branches(n)
	delete(c.live, v)
	return true
}
