// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Keep graph discovery and assignment on the same set of statements.
// A tuple call has a single evaluation and cannot be split this way.
func recordBindings(stmt ir.Node) (ir.Nodes, ir.Nodes) {
	switch as := stmt.(type) {
	case *ir.AssignStmt:
		if as.X != nil {
			return ir.Nodes{as.X}, ir.Nodes{as.Y}
		}
	case *ir.AssignListStmt:
		if as.Op() == ir.OAS2 && len(as.Lhs) == len(as.Rhs) {
			return as.Lhs, as.Rhs
		}
	}
	return nil, nil
}

type graphStore struct {
	addr   recordAddress
	record *localRecord
	leaf   *ir.Name
}

// Capture all destination addresses before evaluating any replacement.
// Stage the right sides with the old bindings, then apply the stores
// from left to right. The normal ownership pass checks the leaf locals,
// including cleanup if a later initializer fails.
func (g *recordGraph) update(stmt ir.Node, needed ir.NameSet, body *ir.Nodes) bool {
	if _, ok := stmt.(*ir.IfStmt); ok {
		return g.join(stmt, needed, body, nil)
	}
	lhs, rhs := recordBindings(stmt)
	if len(lhs) == 0 || !needed.Has(recordBase(lhs[0])) {
		return false
	}
	var decls map[*ir.Name]*ir.Decl
	switch as := stmt.(type) {
	case *ir.AssignStmt:
		if as.Def || as.Y == nil {
			x := recordLocal(g.main, as)
			if x == nil || !recordDecl(as, x) || as.Def && x.Defn != as {
				return false
			}
			if as.Y == nil {
				if !recordType(x.Type()) {
					return false
				}
				g.roots[x] = newRecord(nil, nil)
				return true
			}
			decls = map[*ir.Name]*ir.Decl{x: as.Init()[0].(*ir.Decl)}
		} else if len(as.Init()) != 0 {
			return false
		}
	case *ir.AssignListStmt:
		var ok bool
		if decls, ok = assignmentDecls(g.main, as); !ok {
			return false
		}
	}
	if g.conditional {
		view := recordProjection{roots: g.roots}
		if view.addressTest(lhs, rhs) != nil && g.join(stmt, needed, body, decls) {
			return true
		}
	}
	stores := make([]graphStore, len(lhs))
	for i, x := range lhs {
		if x == nil || rhs[i] == nil || !types.IdenticalStrict(x.Type(), rhs[i].Type()) {
			return false
		}
		if name, ok := x.(*ir.Name); ok && decls[name] != nil {
			if !needed.Has(name) || !recordOperand(name.Type()) || name.Addrtaken() {
				return false
			}
			stores[i].addr.root = name
			continue
		}
		a, ok := g.roots.address(x)
		if !ok {
			return false
		}
		if g.jumps {
			reject(stmt, "cannot jump across shared record replacements")
			return true
		}
		stores[i].addr = a
	}
	var init ir.Nodes
	for i, y := range rhs {
		if recordOperand(y.Type()) {
			stores[i].record = g.roots.sharedRecord(g.main, y, &init)
		} else {
			stores[i].leaf = sharedLeaf(g.main, y, &init)
		}
	}
	if base.Errors() != 0 {
		return true
	}
	edit := g.editor(g.main, nil)
	for _, n := range init {
		body.Append(edit(n))
	}
	for i, s := range stores {
		if !g.install(s, lhs[i]) {
			return true
		}
	}
	return true
}

// A whole-object store preserves the identity seen by pointer aliases.
// Inline projections retain value semantics by copying just the path
// from the anchor to the updated field. No pointer edge is traversed
// while copying, even for recursive graphs.
func (g *recordGraph) install(s graphStore, at ir.Node) bool {
	a := s.addr
	if len(a.path) == 0 {
		if a.root != nil {
			if !g.release(g.loans[recordPlace{root: a.root}], at) {
				return false
			}
			g.roots[a.root] = s.record
			return true
		}
		for p, loan := range g.loans {
			if p.parent == a.object && !g.release(loan, at) {
				return false
			}
		}
		*a.object = *s.record
		return true
	}
	parent := a.object
	if a.root != nil {
		parent = g.roots[a.root]
	}
	last := len(a.path) - 1
	loan := g.loans[recordPlace{parent: parent, key: a.path[last]}]
	for i := last - 1; i >= 0 && loan != nil; i-- {
		loan = loan.children[a.path[i]]
	}
	if !g.release(loan, at) {
		return false
	}
	for i := last; i > 0; i-- {
		key := a.path[i]
		child := parent.children[key]
		if child == nil {
			child = newRecord(nil, nil)
		} else {
			child = child.snapshot()
		}
		parent.children[key] = child
		parent = child
	}
	if s.record != nil {
		parent.children[a.path[0]] = s.record
	} else {
		parent.fields[a.path[0]] = s.leaf
	}
	return true
}
