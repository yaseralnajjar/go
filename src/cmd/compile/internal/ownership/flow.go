// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A flowPoint groups accesses that cannot be separated by a lifetime end.
// In particular, operands of a parallel assignment stay together. A path
// ending in a return or panic has no ordinary successor. Retained uses
// (e.g. deferred pointers) are excluded by the borrow eligibility check.
type flowPoint struct {
	pred []*flowPoint
	uses []flowAccess
	def  *ir.Name
	grow *ir.Name // append can replace and free this backing array
	seen *ir.Name
}

type flowAccess struct {
	loan
	read bool // only the scalar value is observed, never its address
}

type flowGraph struct {
	// Index only the names whose lifetimes are needed by the caller.
	uses  map[*ir.Name][]*flowPoint
	valid bool
}

func (g *flowGraph) edge(from, to *flowPoint) {
	if to != nil {
		to.pred = append(to.pred, from)
	}
}

func (g *flowGraph) record(p *flowPoint, n ir.Node) {
	if n == nil {
		return
	}
	var visit func(n, parent, grand ir.Node) bool
	visit = func(n, parent, grand ir.Node) bool {
		if x, ok := n.(*ir.Name); ok {
			if _, tracked := g.uses[x]; tracked && x != p.def {
				g.uses[x] = append(g.uses[x], p)
				p.uses = append(p.uses, flowAccess{access(x, parent, grand), scalarRead(parent, grand)})
			}
			return false
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n, parent) })
	}
	visit(n, nil, nil)
}

// A scalar load cannot extend the lifetime of an alias. Classify
// unknown contexts as exclusive, including addresses and assignment
// targets. A call can only copy the scalar, even if its result escapes.
func scalarRead(place, context ir.Node) bool {
	if place == nil || !scalarProjection(place) {
		return false
	}
	switch n := context.(type) {
	case *ir.BinaryExpr, *ir.LogicalExpr, *ir.ConvExpr, *ir.CallExpr, *ir.ReturnStmt:
		return true
	case *ir.AssignStmt:
		return n.Y == place
	case *ir.AssignOpStmt:
		return n.Y == place
	}
	return false
}

func scalarProjection(n ir.Node) bool {
	switch n.Op() {
	case ir.ODEREF, ir.ODOTPTR, ir.OINDEX:
		return scalar(n.Type())
	}
	return false
}

// A direct field or element access narrows the root. An unknown index
// or an unrecognized projection conservatively keeps the entire region.
func access(x *ir.Name, parent, grand ir.Node) loan {
	l := whole(x)
	var base ir.Node = x
	if star, ok := parent.(*ir.StarExpr); ok && star.X == x {
		base, parent = star, grand
	}
	switch n := parent.(type) {
	case *ir.SelectorExpr:
		if n.X == base && (n.Op() == ir.ODOTPTR || n.Op() == ir.ODOT) {
			return l.field(n)
		}
	case *ir.IndexExpr:
		if n.X == base && x.Type().IsPtr() && x.Type().Elem().IsArray() {
			i := bound(n.Index, -1)
			return l.elements(i, i+1, n.Type().Size())
		}
	}
	return l
}

// Build predecessors in reverse source order. The two branch targets
// describe the innermost breakable statement and loop, respectively.
type flowTargets struct{ brk, cont *flowPoint }

func (g *flowGraph) list(body ir.Nodes, next *flowPoint, targets flowTargets) *flowPoint {
	for i := len(body) - 1; i >= 0; i-- {
		next = g.stmt(body[i], next, targets)
	}
	return next
}

func (g *flowGraph) stmt(stmt ir.Node, next *flowPoint, targets flowTargets) *flowPoint {
	p := new(flowPoint)
	switch n := stmt.(type) {
	case *ir.BlockStmt:
		p = g.list(n.List, next, targets)
	case *ir.IfStmt:
		g.record(p, n.Cond)
		g.edge(p, g.list(n.Body, next, targets))
		g.edge(p, g.list(n.Else, next, targets))
	case *ir.ForStmt:
		g.record(p, n.Cond)
		post := p
		if n.Post != nil {
			post = g.stmt(n.Post, p, targets)
		}
		g.edge(p, g.list(n.Body, post, flowTargets{next, post}))
		if n.Cond != nil {
			g.edge(p, next)
		}
	case *ir.RangeStmt:
		g.record(p, n.Key)
		g.record(p, n.Value)
		g.edge(p, next)
		g.edge(p, g.list(n.Body, p, flowTargets{next, p}))
		// The range expression runs only once, before the first test.
		init := new(flowPoint)
		g.record(init, n.X)
		g.edge(init, p)
		p = init
	case *ir.SwitchStmt:
		g.record(p, n.Tag)
		hasDefault := false
		for _, cc := range n.Cases {
			hasDefault = hasDefault || len(cc.List) == 0
			for _, v := range cc.List {
				g.record(p, v)
			}
			g.edge(p, g.list(cc.Body, next, flowTargets{next, targets.cont}))
		}
		if !hasDefault {
			g.edge(p, next)
		}
	case *ir.SelectStmt:
		for _, cc := range n.Cases {
			g.record(p, cc.Comm)
			g.edge(p, g.list(cc.Body, next, flowTargets{next, targets.cont}))
		}
	case *ir.BranchStmt:
		if n.Label != nil {
			g.valid = false
		}
		switch n.Op() {
		case ir.OBREAK:
			g.edge(p, targets.brk)
		case ir.OCONTINUE:
			g.edge(p, targets.cont)
		default:
			g.valid = false
		}
	default:
		if as, ok := stmt.(*ir.AssignStmt); ok {
			if as.Def {
				p.def, _ = as.X.(*ir.Name)
			} else if as.Y != nil && as.Y.Op() == ir.OAPPEND {
				p.grow, _ = as.X.(*ir.Name)
			}
		}
		// Includes the declaration and all expression initializers.
		g.record(p, n)
		if n.Op() != ir.ORETURN && n.Op() != ir.OPANIC {
			g.edge(p, next)
		}
		return p
	}
	return g.list(stmt.Init(), p, targets)
}

// liveOut visits points with a path to a use of x before its next
// definition. Compute each name once. The mark in each point avoids a
// per-name allocation and terminates the walk on backedges.
func (g *flowGraph) liveOut(x *ir.Name, visit func(*flowPoint)) {
	var work []*flowPoint
	for _, p := range g.uses[x] {
		work = append(work, p.pred...)
	}
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if p.seen == x {
			continue
		}
		p.seen = x
		visit(p)
		if p.def != x {
			work = append(work, p.pred...)
		}
	}
}

// A view of the initial stack buffer remains valid even when a later append allocates.
// A view of a dynamically allocated buffer must end before the next
// append, which may resize or release that buffer.
func (g *flowGraph) invalidatesView(view, root *ir.Name) bool {
	var binding *flowPoint
	var grows bool
	g.liveOut(view, func(p *flowPoint) {
		if p.def == view {
			binding = p
		}
		if p.grow == root {
			grows = true
		}
	})
	if !grows {
		return false
	}
	if binding == nil {
		return true
	}
	// Look backwards for an earlier append, stopping at the source's
	// definition. Revisit the binding itself on a loop backedge.
	seen := make(map[*flowPoint]bool)
	work := append([]*flowPoint(nil), binding.pred...)
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[p] || p.def == root {
			continue
		}
		if p.grow == root {
			return true
		}
		seen[p] = true
		work = append(work, p.pred...)
	}
	return false
}
