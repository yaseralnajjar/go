// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Each declaration has a unique position on the stack of lexical
// obligations. Recover the links from the lowered program independently
// of the checker's cleanup list. A loop may execute a declaration many
// times, but all incoming paths to that point must agree on its parent.
type dropParents map[*ir.Name]*ir.Name

type dropState struct {
	top    *ir.Name
	moved  *ir.Name // transferred to the saved result, still live during defers
	result *ir.Name
}

func (s dropState) contains(parent dropParents, want *ir.Name) bool {
	for x := s.top; x != nil; x = parent[x] {
		if x == want {
			return true
		}
	}
	return false
}

func (s *dropState) push(parent dropParents, x *ir.Name) bool {
	if _, seen := parent[x]; seen || s.moved != nil {
		return false
	}
	parent[x] = s.top
	s.top = x
	return true
}

func (s *dropState) skipResult(parent dropParents) {
	if s.moved != nil && s.top == s.moved {
		s.top = parent[s.top]
	}
}

func (s *dropState) pop(parent dropParents, x *ir.Name) bool {
	s.skipResult(parent)
	if x == nil || x != s.top || x == s.moved {
		return false
	}
	s.top = parent[x]
	return true
}

func (s *dropState) finish(parent dropParents) {
	s.skipResult(parent)
	s.result, s.moved = nil, nil
}

// A reservation owns a cleanup obligation from the zero declaration
// until a guarded release or a transfer to the caller. Its contents can
// change on each incoming edge. Replacement checks the displaced value
// separately, and moving a value leaves the empty slot on this stack.
type reservations map[*ir.Name]*ir.AssignStmt

func (slots reservations) verify(body ir.Nodes) string {
	g := newForwardGraph()
	f := g.forward
	for x := range slots {
		g.uses[x] = nil
	}
	// Consume the test and its release together only after checking the
	// exact pointer, size and absence of any other effects.
	f.atomic = make(map[ir.Node]bool)
	var results ir.NameSet
	ir.VisitList(body, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.IfStmt:
			if test, ok := v.Cond.(*ir.BinaryExpr); ok {
				x, _ := test.X.(*ir.Name)
				if slots[x] != nil && guardedDrop(v, x) {
					f.atomic[v] = true
				}
			}
		case *ir.ReturnStmt:
			if len(v.Results) == 1 {
				if x, ok := v.Results[0].(*ir.Name); ok && (x.AutoTemp() || x.Class == ir.PPARAMOUT) {
					results.Add(x)
				}
			}
		}
	})
	entry := g.list(body, new(flowPoint), flowTargets{})
	if !g.valid {
		return "unknown control flow"
	}
	parent := make(dropParents)
	return verifyObligations(f, entry, "outstanding reservation at exit", func(p *flowPoint, s *dropState) string {
		stmt := f.stmt[p]
		if as, ok := stmt.(*ir.AssignStmt); ok {
			x, _ := as.X.(*ir.Name)
			if slots[x] == as && (as.Y != nil || !s.push(parent, x)) {
				return "invalid slot declaration"
			}
		}
		for _, use := range p.uses {
			if !s.contains(parent, use.root) {
				return "use outside reserved slot lifetime"
			}
		}
		if s.result != nil && (overwritesHeader(stmt, nil, s.result) || overwritesHeader(stmt, nil, s.moved)) {
			return "overwritten owner result"
		}
		switch n := stmt.(type) {
		case *ir.IfStmt:
			if f.atomic[n] && !s.pop(parent, n.Cond.(*ir.BinaryExpr).X.(*ir.Name)) {
				return "wrong slot release"
			}
		case *ir.CallExpr:
			if borrowRuntimeCall(n) == "ownershipFree" && len(n.Args) != 0 {
				if x, ok := n.Args[0].(*ir.Name); ok && slots[x] != nil {
					return "unguarded slot release"
				}
			}
		case *ir.AssignStmt:
			dst, _ := n.X.(*ir.Name)
			if results.Has(dst) {
				v := n.Y
				if source := relaySource(v); source != nil {
					v = source
				}
				if x, ok := v.(*ir.Name); ok && slots[x] != nil {
					if s.result != nil || !s.contains(parent, x) {
						return "invalid slot transfer"
					}
					s.moved, s.result = x, dst
				}
			}
		case *ir.ReturnStmt:
			if s.result != nil && (len(n.Results) != 1 || n.Results[0] != s.result) {
				return "wrong owner result"
			}
			s.finish(parent)
		}
		return ""
	})
}
