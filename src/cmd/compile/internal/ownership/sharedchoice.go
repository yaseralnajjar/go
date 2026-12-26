// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// All links selected by a branch share a decision, even while discovering
// its arms, before the compiler has emitted the temporary holding it.
type recordTest struct {
	slot *ir.Name
}

// A choice holds links, never copies of their targets. Later writes through
// an alias must remain visible whichever arm the caller took.
type recordChoice struct {
	test    *recordTest
	yes, no *localRecord
}

// A projection records either the stores made along a branch or the
// decisions already taken while projecting a use. A saved test selects
// all its links together, including repeated visits through a cycle.
type recordProjection struct {
	roots   localRecords
	inline  map[recordPlace]*localRecord // private inline paths shared by all arms
	writes  map[recordPlace]*localRecord
	choices map[*recordTest]bool
	borrows map[*ir.Name]*recordBorrow
}

func branchProjection(roots localRecords) recordProjection {
	return recordProjection{
		roots:  roots,
		inline: make(map[recordPlace]*localRecord),
		writes: make(map[recordPlace]*localRecord),
	}
}

// Copying a link can preserve unresolved choices. Dereferencing one
// requires a concrete receiver. Each choice references only earlier
// links, even when the underlying records point back to one another.
func (v recordProjection) value(p recordPlace) *localRecord {
	r := v.writes[p]
	if r == nil {
		r = v.inline[p]
	}
	if r == nil {
		r = v.roots.get(p)
	}
	for r != nil && r.choice != nil {
		c := r.choice
		yes, ok := v.choices[c.test]
		if !ok {
			break
		}
		r = c.no
		if yes {
			r = c.yes
		}
	}
	return r
}

func (v recordProjection) link(p recordPlace) *localRecord {
	r := v.value(p)
	if r != nil && r.choice != nil {
		return nil
	}
	return r
}

// An explicit else arm may still be enclosed by its lexical block.
func recordArm(arm ir.Nodes) ir.Nodes {
	for len(arm) == 1 {
		b, ok := arm[0].(*ir.BlockStmt)
		if !ok || len(b.Init()) != 0 {
			break
		}
		arm = b.List
	}
	return arm
}

// Evaluate both sides against the incoming graph. A parallel assignment
// freezes the addresses, not the previous contents of its destinations.
// In particular, two selected addresses may denote the same link.
func (b *recordBranch) redirect(v *recordProjection, as ir.Node, decls map[*ir.Name]*ir.Decl) bool {
	lhs, rhs := recordBindings(as)
	if len(lhs) == 0 {
		return false
	}
	stores := make([]recordWrite, len(lhs))
	for i, dst := range lhs {
		src := rhs[i]
		if src == nil || len(src.Init()) != 0 || len(dst.Init()) != 0 || !b.needed.Has(recordBase(dst)) || !dst.Type().IsPtr() || !recordOperand(dst.Type()) || !types.IdenticalStrict(dst.Type(), src.Type()) {
			return false
		}
		from := b.target(*v, src, false)
		to := b.target(*v, dst, true)
		if from == nil || to == nil {
			return false
		}
		next := from.load(*v)
		if next == nil {
			return false
		}
		stores[i] = recordWrite{target: to, next: next, dst: dst, declare: decls[to.place.root] != nil}
	}
	for _, s := range stores {
		if !b.store(v, s, nil) {
			return false
		}
	}
	return true
}

func (v recordProjection) addressTest(lhs, rhs ir.Nodes) *recordTest {
	for _, list := range []ir.Nodes{lhs, rhs} {
		for _, x := range list {
			if x == nil {
				continue
			}
			if base, _ := recordStep(x); base != nil {
				if test := v.choiceOperand(base); test != nil {
					return test
				}
			}
		}
	}
	return nil
}

// A decision observes the graph just before its condition. The two
// arms start with that same graph and publish a new projection at the
// join. No condition is moved or duplicated during discovery.
type recordDecision struct {
	cond   ir.Node
	before recordProjection
	arms   [2][]*recordDecision
	test   *recordTest
}

type recordBranch struct {
	needed ir.NameSet
	order  []recordPlace
	first  map[recordPlace]ir.Node
	budget int
}

func (b *recordBranch) note(p recordPlace, at ir.Node) {
	if b.first[p] == nil {
		b.first[p] = at
		b.order = append(b.order, p)
	}
}

// A snapshot is immutable once a branch takes it. Charge the copies
// before descending so a deep nest cannot retain quadratic storage.
func (b *recordBranch) split(v *recordProjection, test *recordTest, visit func(int, *recordProjection) bool) bool {
	b.budget -= 2*len(v.writes) + 1
	if b.budget < 0 {
		return false
	}
	var arms [2]recordProjection
	for i := range arms {
		arms[i] = *v
		arms[i].writes = maps.Clone(v.writes)
		if !visit(i, &arms[i]) {
			return false
		}
	}
	b.budget -= len(arms[0].writes) + len(arms[1].writes)
	if b.budget < 0 {
		return false
	}
	// Reads from either arm now see its final writes. An untouched
	// place still denotes the incoming link, including a prior choice.
	for p := range arms[1].writes {
		if arms[0].writes[p] == nil {
			arms[0].writes[p] = v.value(p)
		}
	}
	for p, yes := range arms[0].writes {
		if no := arms[1].value(p); yes != no {
			if yes == nil || no == nil {
				return false
			}
			arms[0].writes[p] = selectRecord(test, yes, no)
		}
	}
	v.writes = arms[0].writes
	return true
}

func (b *recordBranch) fork(v *recordProjection, n *ir.IfStmt) *recordDecision {
	if len(n.Init()) != 0 {
		return nil
	}
	d := &recordDecision{cond: n.Cond, before: *v, test: new(recordTest)}
	arms := [2]ir.Nodes{n.Body, n.Else}
	ok := b.split(v, d.test, func(i int, arm *recordProjection) bool {
		for _, stmt := range recordArm(arms[i]) {
			if child, ok := stmt.(*ir.IfStmt); ok {
				inner := b.fork(arm, child)
				if inner == nil {
					return false
				}
				d.arms[i] = append(d.arms[i], inner)
			} else if len(stmt.Init()) != 0 || !b.redirect(arm, stmt, nil) {
				return false
			}
		}
		return true
	})
	if !ok {
		return nil
	}
	return d
}

// Materialize each test once in source order. The saved value is true
// exactly when execution enters its true arm. Both arms of an inactive
// parent must skip their tests, including the condition of an else-if.
func (d *recordDecision) emit(g *recordGraph, active ir.Node, body *ir.Nodes) {
	pos := d.cond.Pos()
	save := func(value ir.Node) *ir.Name {
		if active != nil {
			value = typecheck.Expr(ir.NewLogicalExpr(pos, ir.OANDAND, active, value))
		}
		as := ir.NewAssignStmt(pos, nil, value)
		test := bindOwnerSlot(g.main, as, value.Type())
		body.Append(typecheck.Stmt(as))
		return test
	}
	test := save(g.condition(g.main, nil, d.before, d.cond))
	d.test.slot = test
	for _, child := range d.arms[0] {
		child.emit(g, test, body)
	}
	if len(d.arms[1]) != 0 {
		other := save(typecheck.Expr(ir.NewUnaryExpr(pos, ir.ONOT, test)))
		for _, child := range d.arms[1] {
			child.emit(g, other, body)
		}
	}
}

// Check every write, even a temporary change that is undone before
// the join. Publish only after the entire region has been validated.
func (g *recordGraph) join(stmt ir.Node, needed ir.NameSet, body *ir.Nodes, decls map[*ir.Name]*ir.Decl) bool {
	if g.jumps {
		return false
	}
	b := recordBranch{needed: needed, first: make(map[recordPlace]ir.Node), budget: g.budget}
	view := branchProjection(g.roots)
	var d *recordDecision
	if n, ok := stmt.(*ir.IfStmt); ok {
		d = b.fork(&view, n)
		if d == nil || len(b.order) == 0 {
			return false
		}
	} else if !b.redirect(&view, stmt, decls) {
		return false
	}
	// Copied prefixes precede their children. Map each private table
	// back to the same loan path. Only the final link is overwritten.
	prefixes := make(map[*localRecord]*recordLoan)
	for _, p := range b.order {
		loan := g.loans[p]
		if parent := prefixes[p.parent]; parent != nil {
			loan = parent.children[p.key]
		}
		if child := view.inline[p]; child != nil {
			if loan != nil {
				prefixes[child] = loan
			}
			continue
		}
		if !g.release(loan, b.first[p]) {
			return true
		}
	}
	g.budget = b.budget
	if d != nil {
		d.emit(g, nil, body)
	}
	for _, p := range b.order {
		r := view.value(p)
		if r.choice != nil {
			g.conditional = true
		}
		if p.root != nil {
			g.roots[p.root] = r
		} else {
			p.parent.children[p.key] = r
		}
	}
	return true
}

// Preserve one declaration per local across a dispatch. Only the
// assignments are conditional. The ordinary checker sees a zero value
// followed by a complete tuple store on every path. Existing locals
// in a mixed declaration keep their values until the store.
func (g *recordGraph) declaration(fn *ir.Func, site *ir.GoDeferStmt, projection recordProjection, n ir.Node) ir.Node {
	switch as := n.(type) {
	case *ir.AssignStmt:
		x := recordLocal(fn, as)
		if !as.Def || x == nil || x.Defn != as || !recordDecl(as, x) {
			return nil
		}
		if site != nil && (pointer(x.Type()) || view(x.Type())) && as.Y != nil && as.Y.Type() == x.Type() {
			switch rhs := as.Y.(type) {
			case *ir.SelectorExpr, *ir.IndexExpr:
				if test := projection.choiceOperand(rhs); test != nil && !ir.Reassigned(x) {
					return g.borrowChoice(fn, site, projection, as, test)
				}
			case *ir.AddrExpr:
				if test := projection.choiceOperand(rhs); pointer(x.Type()) && rhs.Op() == ir.OADDR && test != nil && !ir.Reassigned(x) {
					return g.borrowChoice(fn, site, projection, as, test)
				}
			case *ir.Name:
				if b := projection.borrows[rhs]; b != nil && !ir.Reassigned(x) {
					projection.borrows[x] = b
					g.tasks.virtual.Add(x)
					return typecheck.Stmt(ir.NewBlockStmt(as.Pos(), nil))
				}
			}
		}
	case *ir.AssignListStmt:
		if !as.Def {
			return nil
		}
		if _, ok := assignmentDecls(fn, as); !ok {
			return nil
		}
	default:
		return nil
	}
	for _, init := range n.Init() {
		x := init.(*ir.Decl).X
		if !plain(x.Type()) || x.Addrtaken() {
			return nil
		}
	}
	// Probe a shallow copy. If there is no choice the source definition
	// and its Defn links must stay intact.
	store := ir.Copy(n)
	switch as := store.(type) {
	case *ir.AssignStmt:
		as.Def = false
		as.SetInit(nil)
	case *ir.AssignListStmt:
		as.Def = false
		as.SetInit(nil)
	}
	test := projection.choiceTest(store)
	if test == nil {
		return nil
	}
	var body ir.Nodes
	for _, init := range n.Init() {
		x := init.(*ir.Decl).X
		x.Defn = nil
		zero := ir.NewAssignStmt(init.Pos(), x, nil)
		zero.SetInit(ir.Nodes{init})
		body.Append(typecheck.Stmt(zero))
	}
	body.Append(g.dispatch(fn, site, projection, store, test))
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body))
}

// Dispatch at a statement boundary so operand evaluation stays in its
// original order. Never duplicate declarations, control flow, hidden
// initializers or launch sites. Only branch on a decision
// needed to reach a remaining operand in this projection.
func (v recordProjection) choiceTest(stmt ir.Node) *recordTest {
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if n.Def || n.Op() != ir.OAS {
			return nil
		}
	case *ir.AssignListStmt:
		if n.Def || n.Op() != ir.OAS2 {
			return nil
		}
	case *ir.AssignOpStmt:
	case *ir.CallExpr:
		if n.GoDefer || n.Op() != ir.OPRINT && n.Op() != ir.OPRINTLN {
			return nil
		}
	default:
		return nil
	}
	return v.choiceOperand(stmt)
}

func (v recordProjection) choiceOperand(n ir.Node) *recordTest {
	var test *recordTest
	if ir.Any(n, func(x ir.Node) bool {
		if len(x.Init()) != 0 || x.Op() == ir.OCLOSURE || x.Op() == ir.ODCL {
			return true
		}
		if name, ok := x.(*ir.Name); ok && test == nil {
			if b := v.borrow(name); b != nil {
				test = b.test
			}
		}
		switch x.Op() {
		case ir.ONAME, ir.ODOT, ir.ODOTPTR, ir.OINDEX:
			if test == nil && x.Type() != nil && x.Type().IsPtr() && recordOperand(x.Type()) {
				if r := v.value(v.place(x)); r != nil && r.choice != nil {
					test = r.choice.test
				}
			}
		}
		return false
	}) {
		return nil
	}
	return test
}

// A later condition can itself read a link selected by a previous
// decision. A saved test is immutable. Short circuit both alternatives
// on that test so exactly one copy of the source expression runs.
func (g *recordGraph) condition(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, cond ir.Node) ir.Node {
	// Keep the original short-circuit edges. Each operand can select
	// its own path without duplicating any later operand or evaluating
	// a load or a call on a skipped edge.
	if op, ok := cond.(*ir.LogicalExpr); ok && len(op.Init()) == 0 {
		x := g.condition(fn, site, view, op.X)
		y := g.condition(fn, site, view, op.Y)
		return typecheck.Expr(ir.NewLogicalExpr(op.Pos(), op.Op(), x, y))
	}
	value := typecheck.Conv(cond, types.Types[types.TBOOL])
	test := view.choiceOperand(value)
	if test == nil {
		return g.project(fn, site, view)(value)
	}
	return g.splitChoices(fn, site, view, value, test, func(key *ir.Name, yes, no ir.Node) ir.Node {
		pos := cond.Pos()
		guard := captureLocal(fn, key)
		taken := ir.NewLogicalExpr(pos, ir.OANDAND, guard, yes)
		skipped := ir.NewLogicalExpr(pos, ir.OANDAND, ir.NewUnaryExpr(pos, ir.ONOT, guard), no)
		return typecheck.Expr(ir.NewLogicalExpr(pos, ir.OOROR, taken, skipped))
	})
}

func (g *recordGraph) dispatch(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, n ir.Node, test *recordTest) ir.Node {
	if body := g.stageReads(fn, site, view, n); body != nil {
		return body
	}
	return g.branchStore(fn, site, view, n, test)
}

func (g *recordGraph) branchStore(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, n ir.Node, test *recordTest) ir.Node {
	return g.splitChoices(fn, site, view, n, test, func(key *ir.Name, yes, no ir.Node) ir.Node {
		return typecheck.Stmt(ir.NewIfStmt(n.Pos(), captureLocal(fn, key), ir.Nodes{yes}, ir.Nodes{no}))
	})
}

func (g *recordGraph) splitChoices(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, n ir.Node, test *recordTest, join func(*ir.Name, ir.Node, ir.Node) ir.Node) ir.Node {
	result, ok := projectChoices(g, fn, site, view, n, test,
		func(n ir.Node) ir.Node { return n },
		func(t *recordTest, yes, no ir.Node) ir.Node { return join(t.slot, yes, no) })
	if !ok {
		return n
	}
	return result
}

// Walk the reachable alternatives depth first. A split adds one copy
// of the original expression or statement. Charge it before descending,
// so independent decisions cannot expand the program exponentially.
// The ordinary guard checks see every leaf and borrow records the union
// of the paths.
func projectChoices[T any](g *recordGraph, fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, n ir.Node, test *recordTest, leaf func(ir.Node) T, join func(*recordTest, T, T) T) (T, bool) {
	cost := recordCost(n)
	view.choices = make(map[*recordTest]bool)
	edit := g.project(fn, site, view)
	var split func(*recordTest) (T, bool)
	split = func(test *recordTest) (T, bool) {
		if test == nil {
			return leaf(edit(ir.DeepCopy(src.NoXPos, n))), true
		}
		var zero T
		if g.budget < cost {
			reject(n, "shared record choices exceed the checked expansion budget")
			return zero, false
		}
		g.budget -= cost
		var arms [2]T
		for i := range arms {
			view.choices[test] = i == 0
			arm, ok := split(view.choiceOperand(n))
			if !ok {
				return zero, false
			}
			arms[i] = arm
		}
		delete(view.choices, test)
		return join(test, arms[0], arms[1]), true
	}
	return split(test)
}

// A worker can borrow an element reached through a saved decision.
// Preserve the decision tree until each use, so a store follows the
// selected link and correlated operands always select the same arm.
type recordBorrow struct {
	test    *recordTest
	yes, no *recordBorrow
	local   *ir.Name
}

func (v recordProjection) borrow(x *ir.Name) *recordBorrow {
	b := v.borrows[x]
	for b != nil && b.test != nil {
		yes, ok := v.choices[b.test]
		if !ok {
			break
		}
		if yes {
			b = b.yes
		} else {
			b = b.no
		}
	}
	return b
}

// Keep an already captured leaf in its original storage. Every path
// has been borrowed through the join, so the worker sees a stable
// pointer or slice header. A derived address must instead disappear
// under cell normalization. No speculative read or bounds check may
// reach executable code.
func (g *recordGraph) borrowChoice(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, as *ir.AssignStmt, test *recordTest) ir.Node {
	pos := as.Pos()
	var body ir.Nodes
	leaf := func(rhs ir.Node) *recordBorrow {
		if as.Y.Op() != ir.OADDR {
			x, ok := rhs.(*ir.Name)
			if !ok || !x.IsClosureVar() || x.Curfn != fn || len(x.Init()) != 0 {
				reject(as, "conditional record borrow requires a captured field on every path")
				return nil
			}
			return &recordBorrow{local: x}
		}
		local := fn.NewLocal(pos, typecheck.LookupNum(".ownershipBorrow", len(fn.Dcl)), rhs.Type())
		def := ir.NewAssignStmt(pos, local, rhs)
		local.Defn, def.Def = def, true
		def.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, local))
		body.Append(typecheck.Stmt(def))
		g.tasks.virtual.Add(local)
		return &recordBorrow{local: local}
	}
	choice, ok := projectChoices(g, fn, site, view, as.Y, test, leaf, func(t *recordTest, yes, no *recordBorrow) *recordBorrow {
		return &recordBorrow{test: t, yes: yes, no: no}
	})
	if !ok {
		return as
	}
	x := as.X.(*ir.Name)
	view.borrows[x] = choice
	g.tasks.virtual.Add(x)
	return typecheck.Stmt(ir.NewBlockStmt(pos, body))
}
