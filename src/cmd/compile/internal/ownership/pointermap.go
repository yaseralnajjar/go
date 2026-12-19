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

// Give a separate lookup followed immediately by a presence test the
// same representation as an if initializer. Either the borrow ends at
// the join, or the missing arm exits and the suffix is the present arm.
func foldEntryGuards(fn *ir.Func) {
	if !slices.ContainsFunc(fn.Dcl, func(v *ir.Name) bool {
		return v.Type().IsMap() && pointer(v.Type().Elem())
	}) {
		return
	}
	fn.Body = foldEntries(fn.Body)
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.BlockStmt:
			v.List = foldEntries(v.List)
		case *ir.IfStmt:
			v.Body = foldEntries(v.Body)
			v.Else = foldEntries(v.Else)
		case *ir.RangeStmt:
			v.Body = foldEntries(v.Body)
		case *ir.ForStmt:
			v.Body = foldEntries(v.Body)
		case *ir.CaseClause:
			v.Body = foldEntries(v.Body)
		case *ir.CommClause:
			v.Body = foldEntries(v.Body)
		}
	})
}

// Walk backwards so an early exit can take the already checked tail.
// Leave a gap for each absorbed declaration. Compact each disjoint
// slice once, without shifting a long suffix for every lookup.
func foldEntries(body ir.Nodes) ir.Nodes {
	var last map[*ir.Name]int
	compact := func(list ir.Nodes) ir.Nodes {
		return slices.DeleteFunc(list, func(n ir.Node) bool { return n == nil })
	}
	for i := len(body) - 2; i >= 0; i-- {
		cond, ok := body[i+1].(*ir.IfStmt)
		if !ok || len(cond.Init()) != 0 || body[i].Op() != ir.OAS && body[i].Op() != ir.OAS2 {
			continue
		}
		cond.SetInit(ir.Nodes{body[i]})
		loan := entryRead(cond)
		if loan == nil {
			cond.SetInit(nil)
			continue
		}
		tail := body[i+2:]
		switch {
		case len(tail) == 0:
			// No later uses.
		case loan.inverted && len(cond.Else) == 0 && exitsArm(cond.Body) && tail[len(tail)-1].Op() != ir.OFALL:
			cond.Else = compact(tail)
			body = body[: i+2 : i+2]
		default:
			// Later folds preserve the order of the remaining guards.
			// Index the enclosing statements once, including captures.
			if last == nil {
				last = lastBindingUses(body)
			}
			if last[loan.value] > i+1 || last[loan.status] > i+1 {
				cond.SetInit(nil)
				continue
			}
		}
		body[i] = nil
	}
	return compact(body)
}

func lastBindingUses(body ir.Nodes) map[*ir.Name]int {
	last := make(map[*ir.Name]int)
	for i, stmt := range body {
		if stmt == nil {
			continue
		}
		for x := range referencedBindings(stmt) {
			last[x] = i
		}
	}
	return last
}

type entryLoan struct {
	value, status *ir.Name
	index         *ir.IndexExpr
	tests         ir.Nodes // short-circuit operands dominated by a successful lookup
	inverted      bool     // the else block holds the loan
}

// entryRead accepts the two private declarations "p := m[k]" and
// "p, ok := m[k]". For the second, unified IR stores the actual lookup
// in the first operand's initializer and copies both results to locals.
func entryRead(cond *ir.IfStmt) *entryLoan {
	if len(cond.Init()) != 1 || len(cond.Cond.Init()) != 0 {
		return nil
	}
	var l entryLoan
	init := cond.Init()[0]
	var value, lookup ir.Node
	switch as := init.(type) {
	case *ir.AssignStmt:
		tests, inverted, ok := presenceGuard(cond.Cond, as.X)
		if !as.Def || !ok {
			return nil
		}
		l.tests, l.inverted = tests, inverted
		value, lookup = as.X, as.Y
	case *ir.AssignListStmt:
		if !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || len(as.Rhs) != 2 {
			return nil
		}
		status, named := as.Lhs[1].(*ir.Name)
		if !named {
			return nil
		}
		l.status = status
		tests, inverted, ok := presenceGuard(cond.Cond, status)
		if !ok {
			return nil
		}
		l.tests, l.inverted = tests, inverted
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
	l.value, l.index = p, idx
	return &l
}

// An entry borrow can end at its last scalar projection. projectedUses
// excludes addresses, captures and transfers, so no other reference can
// extend the loan. Reading the table length cannot invalidate an entry.
// The straight-line test is sufficient when the loan ends before the
// first table operation. Split compound statements only on a conflict.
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
			m, ok := table.(*ir.Name)
			if !ok || entryOverlap(uses, entry, m) {
				return stmt
			}
			return nil
		}
	}
	return nil
}

// entryOverlap checks both the last projection itself and its predecessors.
// A mutation on a disjoint branch can proceed, but a backedge can extend
// the loan through a mutation even after the last textual use.
func entryOverlap(body ir.Nodes, entry, table *ir.Name) bool {
	g := flowGraph{valid: true, uses: map[*ir.Name][]*flowPoint{entry: nil, table: nil}}
	g.list(body, nil, flowTargets{})
	if !g.valid {
		return true
	}
	for _, p := range g.uses[entry] {
		if p.accessesTable(table) {
			return true
		}
	}
	conflict := false
	g.liveOut(entry, func(p *flowPoint) { conflict = conflict || p.accessesTable(table) })
	return conflict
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
	if m, ok := idx.X.(*ir.Name); ok {
		c.entryLoans = append(c.entryLoans, entryBinding{n, v, m})
	}
	c.live[v] = -1
	for _, test := range loan.tests {
		c.value(test)
	}
	c.branches(n)
	delete(c.live, v)
	return true
}
