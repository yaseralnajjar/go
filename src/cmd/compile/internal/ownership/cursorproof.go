// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Read the pre-state at an access. A slice requires both endpoints
// within the visible length. In particular, this proof never authorizes
// extending a slice into the capacity of its owner.
func (a *cursorAnalysis) proves(o cursorOrder, site ir.Node) bool {
	switch s := site.(type) {
	case *ir.IndexExpr:
		buf, ok := s.X.(*ir.Name)
		if !ok || !a.names.Has(buf) || !view(buf.Type()) {
			return false
		}
		if x := beforeCursor(s.Index); x != nil {
			return a.names.Has(x) && o.holds(nil, x, true) && o.holds(x, buf, false)
		}
		x, ok := a.operand(s.Index)
		return ok && o.holds(nil, x, false) && o.holds(x, buf, true)
	case *ir.SliceExpr:
		lo, hi, ok := a.window(s)
		return ok && o.holds(nil, lo, false) && o.holds(lo, hi, false) && o.holds(hi, s.X.(*ir.Name), false)
	case *ir.BinaryExpr:
		// Test impossibility without changing any incoming facts.
		return !a.assume(maps.Clone(o), s, true)
	}
	return false
}

func (a *cursorAnalysis) deadWindow(site ir.Node) bool {
	s, ok := site.(*ir.SliceExpr)
	if !ok {
		return false
	}
	_, _, ok = a.window(s)
	return ok
}

// Resolve correlated positions after dispatch and before error lowering.
// A negative-count guard in a generic reader is meaningful until the
// concrete implementation has supplied its contract. No call is removed.
func (c countProofs) cursorBounds(fn *ir.Func) {
	sites := make(map[ir.Node]*flowPoint)
	guards := make(map[*ir.IfStmt]*ir.BinaryExpr)
	ir.Visit(fn, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.IfStmt:
			test, ok := v.Cond.(*ir.BinaryExpr)
			if !ok || len(v.Init()) != 0 || len(v.Body) != 1 || len(v.Else) != 0 {
				return
			}
			if fail, ok := v.Body[0].(*ir.UnaryExpr); ok && recordPanic(fail) {
				guards[v] = test
				sites[test] = nil
			}
		case *ir.SliceExpr:
			if !v.Bounded() && v.Op() == ir.OSLICE && view(v.Type()) {
				sites[v] = nil
			}
		case *ir.IndexExpr:
			if !v.Bounded() && v.Op() == ir.OINDEX && len(v.Init()) == 0 && v.RType == nil && view(v.X.Type()) {
				sites[v] = nil
			}
		}
	})
	if len(sites) == 0 {
		return
	}
	var a cursorAnalysis
	r := a.graph(fn, sites)
	if r == nil {
		return
	}
	states := a.solve(r)
	at := make(map[*flowPoint][]cursorOrder)
	for path, o := range states {
		at[path.at] = append(at[path.at], o)
	}
	for site, p := range sites {
		// A missing point was not modeled. A modeled point with no
		// incoming states is unreachable, for example the nonempty
		// arm of an initially empty buffer. The backend still emits
		// bounds calls there in unoptimized builds. Only certify
		// ordinary windows with a known header on such paths.
		if p == nil || len(at[p]) == 0 && !a.deadWindow(site) {
			delete(sites, site)
			continue
		}
		for _, o := range at[p] {
			if !a.proves(o, site) {
				delete(sites, site)
				break
			}
		}
	}
	for site := range sites {
		switch v := site.(type) {
		case *ir.IndexExpr:
			v.SetBounded(true)
		case *ir.SliceExpr:
			v.SetBounded(true)
			c.windows[v] = v.X.(*ir.Name)
		}
	}
	if len(guards) != 0 {
		rewriteStatements(fn, func(n ir.Node) ir.Nodes {
			if g, ok := n.(*ir.IfStmt); ok && sites[guards[g]] != nil {
				return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(g.Pos(), nil))}
			}
			return nil
		})
	}
}
