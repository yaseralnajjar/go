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

// Retain the original evaluation point for a lookup separated from
// its presence test. Never move the key expression or intervening work.
type entryGuards map[ir.Node]*ir.IfStmt

func (guards *entryGuards) collect(fn *ir.Func) bool {
	if !slices.ContainsFunc(fn.Dcl, func(v *ir.Name) bool { return v.Type().IsMap() && pointer(v.Type().Elem()) }) {
		return false
	}
	var guarded bool
	fn.Body = guards.fold(fn.Body)
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.BlockStmt:
			v.List = guards.fold(v.List)
		case *ir.IfStmt:
			guarded = guarded || entryRead(v) != nil
			v.Body = guards.fold(v.Body)
			v.Else = guards.fold(v.Else)
		case *ir.RangeStmt:
			v.Body = guards.fold(v.Body)
		case *ir.ForStmt:
			v.Body = guards.fold(v.Body)
		case *ir.CaseClause:
			v.Body = guards.fold(v.Body)
		case *ir.CommClause:
			v.Body = guards.fold(v.Body)
		}
	})
	return guarded || len(*guards) != 0
}

// A separate lookup can share the guard's scope when its results
// are dead at the join. If the missing arm exits, the suffix can
// instead become the present arm. Walk backwards and compact each
// disjoint slice once, without shifting a long suffix for every lookup.
func (guards *entryGuards) fold(body ir.Nodes) ir.Nodes {
	tests := firstBindingTests(body, entryResults)
	if len(tests) == 0 {
		return body
	}
	var last map[*ir.Name]int
	compact := func(list ir.Nodes) ir.Nodes { return slices.DeleteFunc(list, func(n ir.Node) bool { return n == nil }) }
	for i := len(body) - 2; i >= 0; i-- {
		j := tests[i]
		if j == 0 || j >= len(body) {
			continue
		}
		cond := body[j].(*ir.IfStmt)
		if len(cond.Init()) != 0 {
			continue
		}
		loan := guardedEntry(body[i], cond)
		if loan == nil {
			continue
		}
		tail := body[j+1:]
		switch {
		case len(tail) == 0:
			// The guard already ends the block.
		case loan.inverted && len(cond.Else) == 0 && exitsArm(cond.Body) && tail[len(tail)-1].Op() != ir.OFALL:
			cond.Else = compact(tail)
			body = body[: j+1 : j+1]
		default:
			if last == nil {
				last = lastBindingUses(body)
			}
			if last[loan.value] > j || last[loan.status] > j {
				continue
			}
		}
		if j == i+1 {
			cond.SetInit(ir.Nodes{body[i]})
			body[i] = nil
		} else {
			if *guards == nil {
				*guards = make(entryGuards)
			}
			(*guards)[body[i]] = cond
		}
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

func entryRead(cond *ir.IfStmt) *entryLoan {
	if len(cond.Init()) != 1 {
		return nil
	}
	return guardedEntry(cond.Init()[0], cond)
}

func guardedEntry(init ir.Node, cond *ir.IfStmt) *entryLoan {
	l := entrySource(init)
	if l == nil {
		return nil
	}
	subject := l.value
	if l.status != nil {
		subject = l.status
	}
	tests, inverted, ok := presenceGuard(cond.Cond, subject)
	if !ok {
		return nil
	}
	l.tests, l.inverted = tests, inverted
	return l
}

func entryResults(n ir.Node) (*ir.Name, *ir.Name) {
	if x := entrySource(n); x != nil {
		return x.value, x.status
	}
	return nil, nil
}

// entrySource accepts the two private declarations "p := m[k]" and
// "p, ok := m[k]". For the second, unified IR stores the actual lookup
// in the first operand's initializer and copies both results to locals.
func entrySource(init ir.Node) *entryLoan {
	var l entryLoan
	var value, lookup ir.Node
	switch as := init.(type) {
	case *ir.AssignStmt:
		if !as.Def || as.Y == nil || as.Y.Op() != ir.OINDEXMAP {
			return nil
		}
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

// len(m) observes the header without exposing or invalidating an entry.
func accessesEntries(n, table ir.Node) bool {
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if length, ok := n.(*ir.UnaryExpr); ok && length.Op() == ir.OLEN && length.X == table && len(length.Init()) == 0 {
			return false
		}
		if lit, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range lit.Func.ClosureVars {
				if v.Canonical() == table {
					return true
				}
			}
		}
		return n == table || ir.DoChildrenWithHidden(n, visit)
	}
	return visit(n)
}

// An entry borrow can end at its last scalar projection. projectedUses
// excludes addresses, captures and transfers, so no other reference can
// extend the loan. Reading the table length cannot invalidate an entry.
// The straight-line test is sufficient when the loan ends before the
// first table operation. Split compound statements only on a conflict.
func entryConflict(uses ir.Nodes, entry *ir.Name, table, key ir.Node) ir.Node {
	live := false
	var mentions func(ir.Node) bool
	mentions = func(n ir.Node) bool { return n == entry || ir.DoChildrenWithHidden(n, mentions) }
	for _, stmt := range slices.Backward(uses) {
		live = live || mentions(stmt)
		if live && accessesEntries(stmt, table) {
			m, ok := table.(*ir.Name)
			if !ok || entryOverlap(uses, entry, m, key) {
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
func entryOverlap(body ir.Nodes, entry, table *ir.Name, index ir.Node) bool {
	key := entryKey(table, index)
	g := flowGraph{valid: true, uses: map[*ir.Name][]*flowPoint{entry: nil, table: nil}}
	if key != nil {
		g.keys = make(entryKeys)
	}
	g.list(body, nil, flowTargets{})
	if !g.valid {
		return true
	}
	for _, p := range g.uses[entry] {
		if g.keys.conflict(p, table, key, true) {
			return true
		}
	}
	conflict := false
	g.liveOut(entry, func(p *flowPoint) { conflict = conflict || g.keys.conflict(p, table, key, true) })
	return conflict
}

// A lookup awaiting its test must survive every intervening operation.
// Include the entire statement, even paths that bypass the test. Captures
// can outlive a statement and cannot be described by its direct accesses.
func (l *entryLoan) disjointAccess(n ir.Node) bool {
	m, ok := l.index.X.(*ir.Name)
	if !ok {
		return false
	}
	key := entryKey(m, l.index.Index)
	if key == nil || ir.Any(n, func(v ir.Node) bool { return v.Op() == ir.OCLOSURE }) {
		return false
	}
	g := flowGraph{valid: true, uses: map[*ir.Name][]*flowPoint{m: nil}, keys: make(entryKeys)}
	g.list(ir.Nodes{n}, nil, flowTargets{})
	if !g.valid || len(g.uses[m]) == 0 {
		return false
	}
	for _, p := range g.uses[m] {
		if g.keys.conflict(p, m, key, true) {
			return false
		}
	}
	return true
}

// Check the key at its original evaluation point. Do not make the
// pointer live until the matching test. The block pass has checked
// for earlier uses again after lowering. The selected entry must stay intact
// across the intervening statements, even on a loop backedge.
func (c *checker) holdEntry(init ir.Node, gap ir.Nodes, cond *ir.IfStmt) bool {
	if len(cond.Init()) != 0 {
		return false
	}
	l := guardedEntry(init, cond)
	if l == nil || l.status != nil && (l.status.Defn != init || l.status.Addrtaken()) {
		return false
	}
	for _, n := range gap {
		if accessesEntries(n, l.index.X) && !l.disjointAccess(n) {
			reject(n, "cannot access the table before testing the borrowed entry")
			return true
		}
	}
	c.checkEntry(init, l)
	if c.heldEntries == nil {
		c.heldEntries = make(map[*ir.IfStmt]*entryLoan)
	}
	c.heldEntries[cond] = l
	return true
}

func (c *checker) checkEntry(init ir.Node, l *entryLoan) {
	c.mapIndex(l.index)
	for _, d := range init.Init() {
		if d.Op() != ir.ODCL || len(d.Init()) != 0 {
			reject(d, "unexpected initialization of map borrow")
		}
	}
}

func (c *checker) borrowEntry(n *ir.IfStmt) bool {
	loan := c.heldEntries[n]
	if loan != nil {
		delete(c.heldEntries, n)
	} else {
		loan = entryRead(n)
		if loan == nil {
			return false
		}
		c.checkEntry(n.Init()[0], loan)
	}
	v, idx := loan.value, loan.index
	present, absent := n.Body, n.Else
	if loan.inverted {
		present, absent = absent, present
	}
	uses := append(loan.tests[:len(loan.tests):len(loan.tests)], present...)
	if !c.entryUses(uses, v) {
		reject(n, "map entry loan requires scalar projections or immediate checked calls")
		return true
	}
	if stmt := entryConflict(uses, v, idx.X, idx.Index); stmt != nil {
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
		c.entryLoans = append(c.entryLoans, entryBinding{stmt: n, value: v, table: m, status: loan.status})
	}
	c.live[v] = -1
	for _, test := range loan.tests {
		c.value(test)
	}
	c.branches(n)
	delete(c.live, v)
	return true
}
