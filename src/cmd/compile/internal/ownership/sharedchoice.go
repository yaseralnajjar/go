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

// A choice holds links, never copies of their targets. Later writes through
// an alias must remain visible whichever arm the caller took.
type recordChoice struct {
	test    *ir.Name
	yes, no *localRecord
}

// A projection records either the stores made along a branch or the
// decisions already taken while projecting a use. A saved test selects
// all its links together, including repeated visits through a cycle.
type recordProjection struct {
	roots   localRecords
	writes  map[recordPlace]*localRecord
	choices map[*ir.Name]bool
}

// Copying a link can preserve unresolved choices. Dereferencing one
// requires a concrete receiver. Each choice references only earlier
// links, even when the underlying records point back to one another.
func (v recordProjection) value(p recordPlace) *localRecord {
	r := v.writes[p]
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

// Each arm starts in the same graph. Only assignments of initialized
// links may disappear into the projection. Read the complete tuple
// before publishing any of its writes to the next statement.
func (v recordProjection) redirect(as ir.Node, needed ir.NameSet, note func(recordPlace, ir.Node)) bool {
	lhs, rhs := recordBindings(as)
	if len(as.Init()) != 0 || len(lhs) == 0 {
		return false
	}
	type store struct {
		place recordPlace
		next  *localRecord
	}
	stores := make([]store, len(lhs))
	for i, dst := range lhs {
		src := rhs[i]
		if src == nil || !needed.Has(recordBase(dst)) || !dst.Type().IsPtr() || !recordOperand(dst.Type()) || !types.IdenticalStrict(dst.Type(), src.Type()) {
			return false
		}
		// An inline child can be shared by two value copies. Updating
		// it would require copying the path back to its parent.
		if dst.Op() != ir.ONAME {
			base, _ := recordStep(dst)
			if base == nil || !base.Type().IsPtr() && base.Op() != ir.ONAME {
				return false
			}
		}
		p := v.place(dst)
		next := v.value(v.place(src))
		if v.value(p) == nil || next == nil {
			return false
		}
		stores[i] = store{p, next}
	}
	for i, s := range stores {
		note(s.place, lhs[i])
		v.writes[s.place] = s.next
	}
	return true
}

// A decision observes the graph just before its condition. The two
// arms start with that same graph and publish a new projection at the
// join. No condition is moved or duplicated during discovery.
type recordDecision struct {
	cond   ir.Node
	before recordProjection
	arms   [2][]*recordDecision
	links  []*recordChoice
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
func (b *recordBranch) fork(v *recordProjection, n *ir.IfStmt) *recordDecision {
	if len(n.Init()) != 0 || 2*len(v.writes) > b.budget {
		return nil
	}
	b.budget -= 2 * len(v.writes)
	d := &recordDecision{cond: n.Cond, before: *v}
	var arms [2]recordProjection
	for i, arm := range []ir.Nodes{n.Body, n.Else} {
		arms[i] = recordProjection{roots: v.roots, writes: maps.Clone(v.writes)}
		for _, stmt := range recordArm(arm) {
			if child, ok := stmt.(*ir.IfStmt); ok {
				inner := b.fork(&arms[i], child)
				if inner == nil {
					return nil
				}
				d.arms[i] = append(d.arms[i], inner)
			} else if !arms[i].redirect(stmt, b.needed, b.note) {
				return nil
			}
		}
	}
	// A deep branch may introduce many links at its innermost join.
	// Bound the number of merges as well as the incoming snapshots.
	b.budget -= len(arms[0].writes) + len(arms[1].writes)
	if b.budget < 0 {
		return nil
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
			link := &recordChoice{yes: yes, no: no}
			d.links = append(d.links, link)
			arms[0].writes[p] = &localRecord{choice: link}
		}
	}
	*v = arms[0]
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
	test := save(g.condition(d.before, d.cond))
	for _, link := range d.links {
		link.test = test
	}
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
func (g *recordGraph) join(stmt ir.Node, needed ir.NameSet, body *ir.Nodes) bool {
	n, ok := stmt.(*ir.IfStmt)
	if !ok || g.jumps {
		return false
	}
	b := recordBranch{needed: needed, first: make(map[recordPlace]ir.Node), budget: g.budget}
	view := recordProjection{roots: g.roots, writes: make(map[recordPlace]*localRecord)}
	d := b.fork(&view, n)
	if d == nil || len(b.order) == 0 {
		return false
	}
	for _, p := range b.order {
		if !g.release(p, b.first[p]) {
			return true
		}
	}
	g.budget = b.budget
	d.emit(g, nil, body)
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

// Dispatch at a statement boundary so operand evaluation stays in its
// original order. Never duplicate declarations, control flow, hidden
// initializers or launch sites. Only branch on a decision
// needed to reach a remaining operand in this projection.
func (v recordProjection) choiceTest(stmt ir.Node) *ir.Name {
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

func (v recordProjection) choiceOperand(n ir.Node) *ir.Name {
	var test *ir.Name
	if ir.Any(n, func(x ir.Node) bool {
		if len(x.Init()) != 0 || x.Op() == ir.OCLOSURE || x.Op() == ir.ODCL {
			return true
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
func (g *recordGraph) condition(view recordProjection, cond ir.Node) ir.Node {
	value := typecheck.Conv(cond, types.Types[types.TBOOL])
	test := view.choiceOperand(value)
	if test == nil {
		return g.project(g.main, nil, view)(value)
	}
	return g.splitChoices(g.main, nil, view, value, test, func(key *ir.Name, yes, no ir.Node) ir.Node {
		pos := cond.Pos()
		taken := ir.NewLogicalExpr(pos, ir.OANDAND, key, yes)
		skipped := ir.NewLogicalExpr(pos, ir.OANDAND, ir.NewUnaryExpr(pos, ir.ONOT, key), no)
		return typecheck.Expr(ir.NewLogicalExpr(pos, ir.OOROR, taken, skipped))
	})
}

func (g *recordGraph) dispatch(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, n ir.Node, test *ir.Name) ir.Node {
	return g.splitChoices(fn, site, view, n, test, func(key *ir.Name, yes, no ir.Node) ir.Node {
		return typecheck.Stmt(ir.NewIfStmt(n.Pos(), captureLocal(fn, key), ir.Nodes{yes}, ir.Nodes{no}))
	})
}

// Walk the reachable alternatives depth first. A split adds one copy
// of the original expression or statement. Charge it before descending,
// so independent decisions cannot expand the program exponentially.
// The ordinary guard checks see every leaf and borrow records the union
// of the paths.
func (g *recordGraph) splitChoices(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection, n ir.Node, test *ir.Name, join func(*ir.Name, ir.Node, ir.Node) ir.Node) ir.Node {
	cost := recordCost(n)
	view.choices = make(map[*ir.Name]bool)
	edit := g.project(fn, site, view)
	var split func(*ir.Name) ir.Node
	split = func(test *ir.Name) ir.Node {
		if test == nil {
			return edit(ir.DeepCopy(src.NoXPos, n))
		}
		if g.budget < cost {
			return nil
		}
		g.budget -= cost
		var arms [2]ir.Node
		for i := range arms {
			view.choices[test] = i == 0
			arm := split(view.choiceOperand(n))
			if arm == nil {
				return nil
			}
			arms[i] = arm
		}
		delete(view.choices, test)
		return join(test, arms[0], arms[1])
	}
	if result := split(test); result != nil {
		return result
	}
	reject(n, "shared record choices exceed the checked expansion budget")
	return n
}
