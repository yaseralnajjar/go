// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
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

// A projection resolves all links selected by one decision together. The
// default view deliberately cannot follow an unresolved link, including
// when computing an assignment address or projecting a later store.
type recordProjection struct {
	roots  localRecords
	writes map[recordPlace]*localRecord // stores so far on one arm
	test   *ir.Name
	yes    bool
}

func (v recordProjection) link(p recordPlace) *localRecord {
	if r := v.writes[p]; r != nil {
		return r
	}
	r := v.roots.get(p)
	if r == nil || r.choice == nil {
		return r
	}
	c := r.choice
	if c.test != v.test {
		return nil
	}
	if v.yes {
		return c.yes
	}
	return c.no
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
		next := v.receiver(src)
		if v.link(p) == nil || next == nil {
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

// Keep one saved test for all changed links, even when several names
// alias a destination. Every write requires the prior launch to have
// joined, including a temporary change that the arm later undoes.
func (g *recordGraph) join(stmt ir.Node, needed ir.NameSet, body *ir.Nodes) bool {
	n, ok := stmt.(*ir.IfStmt)
	if !ok || len(n.Init()) != 0 || g.jumps {
		return false
	}
	var order []recordPlace
	first := make(map[recordPlace]ir.Node)
	note := func(p recordPlace, at ir.Node) {
		if first[p] == nil {
			first[p] = at
			order = append(order, p)
		}
	}
	arms := [2]recordProjection{}
	for i, arm := range []ir.Nodes{n.Body, n.Else} {
		arms[i] = recordProjection{roots: g.roots, writes: make(map[recordPlace]*localRecord)}
		for _, as := range recordArm(arm) {
			if !arms[i].redirect(as, needed, note) {
				return false
			}
		}
	}
	if len(order) == 0 {
		return false
	}
	for _, p := range order {
		if !g.release(p, first[p]) {
			return true
		}
	}
	save := ir.NewAssignStmt(n.Pos(), nil, g.editor(g.main, nil)(n.Cond))
	test := bindOwnerSlot(g.main, save, n.Cond.Type())
	body.Append(typecheck.Stmt(save))
	for _, p := range order {
		yes, no := arms[0].link(p), arms[1].link(p)
		r := yes
		if yes != no {
			r = &localRecord{choice: &recordChoice{test: test, yes: yes, no: no}}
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
// initializers or launch sites. A second independent choice on the same
// path stays unresolved instead of producing exponential code.
func (roots localRecords) choiceTest(stmt ir.Node) *ir.Name {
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
	var test *ir.Name
	if ir.Any(stmt, func(x ir.Node) bool {
		if len(x.Init()) != 0 || x.Op() == ir.OCLOSURE || x.Op() == ir.ODCL {
			return true
		}
		switch x.Op() {
		case ir.ONAME, ir.ODOT, ir.ODOTPTR, ir.OINDEX:
			if x.Type() != nil && x.Type().IsPtr() && recordOperand(x.Type()) {
				if r := roots.get(roots.place(x)); r != nil && r.choice != nil {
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

func (g *recordGraph) dispatch(fn *ir.Func, site *ir.GoDeferStmt, n ir.Node, test *ir.Name) ir.Node {
	arm := func(yes bool) ir.Nodes {
		edit := g.project(fn, site, recordProjection{roots: g.roots, test: test, yes: yes})
		return ir.Nodes{edit(ir.DeepCopy(src.NoXPos, n))}
	}
	return typecheck.Stmt(ir.NewIfStmt(n.Pos(), captureLocal(fn, test), arm(true), arm(false)))
}
