// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A row of a frozen table outlives every caller. Keep the original Go
// pointer, including nil for a miss. The pointer confers neither write
// permission nor a cleanup obligation.
func (t frozenTables) row(fn *ir.Func, v ir.Node) frozenSet {
	p, ok := v.(*ir.Name)
	if !ok || p.Class != ir.PAUTO || p.Curfn != fn || p.IsClosureVar() || p.Addrtaken() || !pointer(p.Type()) {
		return nil
	}
	as, ok := p.Defn.(*ir.AssignStmt)
	if !ok || as.X != p || !as.Def || ir.Reassigned(p) {
		return nil
	}
	a, ok := as.Y.(*ir.AddrExpr)
	if !ok || a.Op() != ir.OADDR || len(a.Init()) != 0 {
		return nil
	}
	idx, ok := a.X.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || len(idx.Init()) != 0 || !types.Identical(idx.Type(), p.Type().Elem()) {
		return nil
	}
	rows, ok := idx.X.(*ir.Name)
	if !ok || rows.Class != ir.PPARAM || rows.Curfn != fn || !view(rows.Type()) {
		return nil
	}
	return t[rows]
}

// Both forms of lookup return nil or a borrow of static storage.
// A private helper may depend on its closed set of callers. An
// exported lookup must establish the lifetime from its own body.
func (t frozenTables) recordLookups(pkg *ir.Package, checked []*ir.Func) {
	for _, fn := range checked {
		sig := fn.Type()
		if sig.NumResults() != 1 || sig.Result(0).Sym != nil || !sig.Result(0).Type.IsPtr() || !concreteBody(fn) {
			continue
		}
		fact, known := pkg.OwnershipSummaries[fn]
		switch {
		case fact.Frozen && !types.IsExported(fn.Sym().Name) && fact.Result == 0 && freshPointerType(sig):
			if !lookupReturns(fn, func(v ir.Node) bool { return t.row(fn, v) != nil }) {
				continue
			}
			fact.FrozenRow = true
		case !known && rowLookupSignature(fn):
			if !lookupReturns(fn, func(v ir.Node) bool { return returnedRow(fn, v) != nil }) {
				continue
			}
			fact.Result = rowResult
		default:
			continue
		}
		saveSummary(pkg, fn, fact)
	}
}

// At least one return must establish the origin of a non-nil row.
// Check the actual bounds at each return in the statement pass.
func lookupReturns(fn *ir.Func, row func(ir.Node) bool) bool {
	found := false
	invalid := ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return false
		}
		if len(ret.Results) != 1 || len(ret.Results[0].Init()) != 0 {
			return true
		}
		v := ret.Results[0]
		if ir.IsNil(v) {
			return false
		}
		found = true
		return !row(v)
	})
	return found && !invalid
}

func guardedLookup(fn *ir.Func) bool {
	if fn == nil {
		return false
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	return fact.FrozenRow || fact.Result == rowResult
}

func frozenLookup(fn *ir.Func) bool {
	return fn != nil && typecheck.Target.OwnershipSummaries[fn].FrozenRow
}

// Prefer a checked row borrow over a move, including inside the loop
// that finds it. Ordinary bounds checking still applies to the index.
func (c *checker) bindRow(p *ir.Name, as *ir.AssignStmt) bool {
	if !frozenLookup(c.fn) || p.Defn != as {
		return false
	}
	rows := c.tables.row(c.fn, p)
	if len(rows) == 0 {
		return false
	}
	if l := c.borrow(as.Y); c.tables[l.root] == nil {
		reject(as, "expected a frozen table element")
	}
	c.tables[p] = rows
	c.live[p] = -1
	c.bindings = append(c.bindings, p)
	return true
}

// A nullable lookup is borrowed only on the non-nil edge of the if
// that declares it. No other call context may treat the result as fresh.
func (c *checker) borrowLookup(n *ir.IfStmt) bool {
	if len(n.Init()) != 1 {
		return false
	}
	as, ok := n.Init()[0].(*ir.AssignStmt)
	if !ok || !as.Def || !guardedLookup(directTarget(as.Y)) {
		return false
	}
	call := as.Y.(*ir.CallExpr)
	p, ok := as.X.(*ir.Name)
	test, cmp := n.Cond.(*ir.BinaryExpr)
	if !ok || p.Class != ir.PAUTO || p.Curfn != c.fn || p.Defn != as || p.Addrtaken() || ir.Reassigned(p) ||
		!cmp || test.Op() != ir.ONE || test.X != p || !ir.IsNil(test.Y) || len(test.Y.Init()) != 0 || len(test.Init()) != 0 ||
		len(call.Init()) != 0 || call.GoDefer || call.IsDDD || !types.Identical(p.Type(), call.Type()) {
		reject(n, "frozen table lookup requires an immediate non-nil test")
		return true
	}
	for _, decl := range as.Init() {
		if d, ok := decl.(*ir.Decl); !ok || d.X != p || len(d.Init()) != 0 {
			reject(decl, "unexpected initialization of table borrow")
			return true
		}
	}
	if !absentRowUnused(n, p) {
		reject(n, "absent table row cannot be borrowed")
		return true
	}
	if c.effects.lookups == nil {
		c.effects.lookups = make(map[*ir.CallExpr]lookupGuard)
	}
	target := directTarget(call)
	c.effects.lookups[call] = lookupGuard{n, p, target}
	c.call(call, false)
	if rowLookup(target) {
		// Keep the defining call visible to the pre-walk audit.
		call.NoInline = true
	} else {
		c.tables[p] = frozenSet{}
	}
	c.live[p] = -1
	c.branches(n)
	delete(c.live, p)
	return true
}

func absentRowUnused(stmt *ir.IfStmt, row *ir.Name) bool {
	for _, s := range stmt.Else {
		if ir.Any(s, func(n ir.Node) bool { return n == row || n.Op() == ir.OCLOSURE }) {
			return false
		}
	}
	return true
}

// Keep the identities checked before rewriting. A call can retain its
// address even when moved out of the conditional or retargeted.
type lookupGuard struct {
	stmt   *ir.IfStmt
	row    *ir.Name
	target *ir.Func
}

func (g lookupGuard) valid(call *ir.CallExpr, assignment, guard ir.Node) bool {
	if g.stmt == nil || guard != g.stmt || len(g.stmt.Init()) != 1 || g.stmt.Init()[0] != assignment {
		return false
	}
	as, ok := assignment.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != g.row || as.Y != call || g.row.Defn != as || g.row.Addrtaken() ||
		call.GoDefer || call.IsDDD || len(call.Init()) != 0 || directTarget(call) != g.target {
		return false
	}
	test, ok := g.stmt.Cond.(*ir.BinaryExpr)
	return ok && test.Op() == ir.ONE && test.X == g.row && ir.IsNil(test.Y) &&
		len(test.Init()) == 0 && len(test.Y.Init()) == 0 && absentRowUnused(g.stmt, g.row)
}

// Do not let a new lowering turn a lookup into a factory, capture a
// borrowed row in a closure or bypass the source-level nil check.
func (e *effects) verifyLookups(pkg *ir.Package) {
	if len(e.tables) == 0 && len(e.lookups) == 0 {
		found := false
		for _, fact := range pkg.OwnershipSummaries {
			if fact.Result == rowResult {
				found = true
				break
			}
		}
		if !found {
			return
		}
	}

	var visit func(ir.Node, ir.Node, ir.Node, ir.Node) bool
	visit = func(n, parent, assignment, guard ir.Node) bool {
		switch v := n.(type) {
		case *ir.Name:
			if v.Class == ir.PFUNC && guardedLookup(v.Func) {
				call, ok := parent.(*ir.CallExpr)
				if !ok || call.Fun != v || call.Op() != ir.OCALLFUNC || !e.lookups[call].valid(call, assignment, guard) {
					reject(v, "frozen table lookup requires a guarded direct call")
					return true
				}
				delete(e.lookups, call)
			}
		case *ir.ClosureExpr:
			for _, x := range v.Func.ClosureVars {
				if p := x.Canonical(); e.tables[p] != nil && pointer(p.Type()) || rowBinding(p) != nil {
					reject(n, "cannot capture a frozen table row")
					return true
				}
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n, parent, assignment) })
	}
	for _, fn := range pkg.Funcs {
		for _, stmt := range fn.Body {
			if visit(stmt, nil, nil, nil) {
				return
			}
		}
	}
	for _, guard := range e.lookups {
		reject(guard.stmt, "lost guarded table lookup")
	}
}
