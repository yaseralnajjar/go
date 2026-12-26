// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Read the pre-state at an access. A slice requires both endpoints
// within the visible length. In particular, this proof never authorizes
// extending a slice into the capacity of its owner.
func (a *cursorAnalysis) proves(o cursorOrder, site ir.Node) bool {
	switch s := site.(type) {
	case *ir.IndexExpr:
		buf, ok := s.X.(*ir.Name)
		if !ok || !a.names.Has(buf) || !cursorHeaderType(buf.Type()) {
			return false
		}
		if end := a.reverseEnd(o, s.Index); end != nil {
			return o.holds(end, buf, false)
		}
		if sub, ok := s.Index.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && sub.Type() == types.Types[types.TINT] && sub.RType == nil && len(sub.Init()) == 0 && len(sub.Y.Init()) == 0 {
			x, ok := a.operand(sub.X)
			return ok && x != nil && o.covers(x, bound(sub.Y, -1)) && o.holds(x, buf, false)
		}
		x, ok := a.operand(s.Index)
		return ok && o.holds(nil, x, false) && o.holds(x, buf, true)
	case *ir.SliceExpr:
		if lo, hi, ok := a.window(s); ok {
			return o.holds(nil, lo, false) && o.holds(lo, hi, false) && o.holds(hi, s.X.(*ir.Name), false)
		}
		if start, ok := a.computedStart(s); ok {
			return o.fitsStart(start) && o.holds(start.hi, s.X.(*ir.Name), false)
		}
		return a.remaining(o, s)
	case *ir.BinaryExpr:
		// Test impossibility without changing any incoming facts.
		return !a.assume(maps.Clone(o), s, true)
	}
	return false
}

// covers reports whether x-k is nonnegative and strictly below x.
func (o cursorOrder) covers(x *ir.Name, k int64) bool {
	if k <= 1 {
		return k == 1 && o.holds(nil, x, true)
	}
	for p := range o {
		if p.kind == cursorFloor && p.width == x && p.floor >= k {
			return true
		}
	}
	return false
}

// For buf[:end-used], first prove that the subtraction cannot
// overflow. The result then lies between zero and end. A nonzero
// starting position needs the stronger bound start+used <= end.
func (a *cursorAnalysis) remaining(o cursorOrder, s *ir.SliceExpr) bool {
	buf, ok := s.X.(*ir.Name)
	if !ok || !a.names.Has(buf) || !view(buf.Type()) || s.Op() != ir.OSLICE || s.Max != nil || len(s.Init()) != 0 {
		return false
	}
	sub, ok := s.High.(*ir.BinaryExpr)
	if !ok || sub.Op() != ir.OSUB || sub.Type() != types.Types[types.TINT] || sub.RType != nil || len(sub.Init()) != 0 {
		return false
	}
	end, eok := a.operand(sub.X)
	used, uok := a.operand(sub.Y)
	if !eok || !uok || !o.holds(nil, used, false) || !o.holds(used, end, false) || !o.holds(end, buf, false) {
		return false
	}
	if s.Low == nil {
		return true
	}
	start, ok := a.operand(s.Low)
	if !ok || !o.holds(nil, start, false) {
		return false
	}
	_, fits := o[cursorRelation{lo: start, hi: end, width: used}]
	return fits || o.holds(start, nil, false)
}

func (a *cursorAnalysis) pureAccess(site ir.Node) bool {
	var base ir.Node
	switch s := site.(type) {
	case *ir.IndexExpr:
		if !a.pureBound(s.Index) {
			return false
		}
		base = s.X
	case *ir.SliceExpr:
		if s.Max != nil || len(s.Init()) != 0 || !a.pureBound(s.Low) || !a.pureBound(s.High) {
			return false
		}
		base = s.X
	default:
		return false
	}
	header, ok := base.(*ir.Name)
	return ok && a.names.Has(header) && cursorHeaderType(header.Type())
}

func (a *cursorAnalysis) pureBound(n ir.Node) bool {
	if n == nil {
		return true
	}
	if _, ok := a.operand(n); ok || len(n.Init()) == 0 && n.Type().IsInteger() && ir.IsSmallIntConst(n) {
		return true
	}
	b, ok := n.(*ir.BinaryExpr)
	return ok && len(b.Init()) == 0 && b.RType == nil && b.Type().IsInteger() &&
		nonTrappingArithmetic(b.Op()) && a.pureBound(b.X) && a.pureBound(b.Y)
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
			if !v.Bounded() && (v.Op() == ir.OSLICE || v.Op() == ir.OSLICESTR) && cursorHeaderType(v.Type()) {
				sites[v] = nil
			}
		case *ir.IndexExpr:
			if !v.Bounded() && v.Op() == ir.OINDEX && len(v.Init()) == 0 && v.RType == nil && cursorHeaderType(v.X.Type()) {
				sites[v] = nil
			}
		}
	})
	if len(sites) == 0 {
		return
	}
	var a cursorAnalysis
	r := a.graph(fn, sites, nil)
	if r == nil {
		return
	}
	states := a.solve(r)
	at := make(map[*flowPoint][]cursorOrder)
	for path, o := range states {
		at[path.at] = append(at[path.at], o)
	}
	// A missing point was not modeled. A modeled point with no
	// incoming states is unreachable, but the backend can still emit
	// a bounds call there. In that case only certify pure accesses.
	var refine map[ir.Node]*flowPoint
	for site, p := range sites {
		if p == nil || len(at[p]) == 0 && !a.pureAccess(site) {
			delete(sites, site)
			continue
		}
		for _, o := range at[p] {
			if !a.proves(o, site) {
				delete(sites, site)
				if a.pureAccess(site) {
					if refine == nil {
						refine = make(map[ir.Node]*flowPoint)
					}
					refine[site] = p
				}
				break
			}
		}
	}
	if len(refine) > 0 {
		a.refineBounds(r, refine, sites)
	}
	for site := range sites {
		switch v := site.(type) {
		case *ir.IndexExpr:
			v.SetBounded(true)
		case *ir.SliceExpr:
			v.SetBounded(true)
			if v.Op() == ir.OSLICE {
				c.windows[v] = v.X.(*ir.Name)
			}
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
