// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"

	"cmd/compile/internal/abt"
	"cmd/compile/internal/ir"
)

// Number acquisitions as the verifier discovers them. Each declaration
// is visited once. All incoming paths, including backedges, must agree
// on the live set before a declaration can run again. Thus larger keys
// always denote younger obligations on the same path.
type dropOrder map[*ir.Name]int32

type dropState struct {
	live   abt.T    // persistent, shared by predecessor and sibling states
	moved  *ir.Name // transferred to the saved result, still live during defers
	result *ir.Name
}

func (s dropState) equal(t dropState) bool {
	return s.moved == t.moved && s.result == t.result && s.live.Equals(&t.live)
}

func (s dropState) contains(order dropOrder, x *ir.Name) bool {
	return x != nil && s.live.Find(order[x]) == x
}

func (s *dropState) push(order dropOrder, x *ir.Name) bool {
	if x == nil || order[x] != 0 || s.moved != nil || len(order) == math.MaxInt32 {
		return false
	}
	key := int32(len(order) + 1)
	order[x] = key
	s.live.Insert(key, x)
	return true
}

func (s *dropState) skipResult() {
	if _, top := s.live.Max(); s.moved != nil && top == s.moved {
		s.live.DeleteMax()
	}
}

func (s *dropState) pop(x *ir.Name) bool {
	s.skipResult()
	_, top := s.live.Max()
	if x == nil || x != top || x == s.moved {
		return false
	}
	s.live.DeleteMax()
	return true
}

// Only an explicitly scheduled last use can retire an older owner.
// The order identifies the allocation independently of that schedule.
// Every subsequent access or transfer must still find a live owner.
func (s *dropState) release(order dropOrder, x, early *ir.Name) bool {
	if early == nil {
		return s.pop(x)
	}
	return s.moved == nil && early == x && s.live.Delete(order[x]) == x
}

func (s *dropState) finish() {
	s.skipResult()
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
	order := make(dropOrder)
	return verifyObligationsFunc(f, entry, "outstanding reservation at exit", dropState.equal, func(p *flowPoint, s *dropState) string {
		stmt := f.stmt[p]
		if as, ok := stmt.(*ir.AssignStmt); ok {
			x, _ := as.X.(*ir.Name)
			if slots[x] == as && (as.Y != nil || !s.push(order, x)) {
				return "invalid slot declaration"
			}
		}
		for _, use := range p.uses {
			if !s.contains(order, use.root) {
				return "use outside reserved slot lifetime"
			}
		}
		if s.result != nil && (overwritesHeader(stmt, nil, s.result) || overwritesHeader(stmt, nil, s.moved)) {
			return "overwritten owner result"
		}
		switch n := stmt.(type) {
		case *ir.IfStmt:
			if f.atomic[n] && !s.pop(n.Cond.(*ir.BinaryExpr).X.(*ir.Name)) {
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
					if s.result != nil || !s.contains(order, x) {
						return "invalid slot transfer"
					}
					s.moved, s.result = x, dst
				}
			}
		case *ir.ReturnStmt:
			if s.result != nil && (len(n.Results) != 1 || n.Results[0] != s.result) {
				return "wrong owner result"
			}
			s.finish()
		}
		return ""
	})
}
