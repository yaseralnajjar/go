// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Use the same backwards liveness check as a channel send. A Put
// consumes its argument on every path, including the path that evicts
// an older object. A new execution of Get starts a new lifetime.
func (p *poolPlan) verify(fn *ir.Func) {
	for _, x := range fn.ClosureVars {
		if p.owners.Has(x.Canonical()) {
			reject(x, "sync.Pool owner cannot be captured")
			return
		}
	}
	var reads presenceReads
	var moved ir.NameSet
	events := make(map[ir.Node]*flowPoint)
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		if p.defs[n] {
			return false
		}
		if c := p.gets[n]; c.pool != nil {
			if c.owner.Addrtaken() || ir.Reassigned(c.owner) || c.ok != nil && ir.Reassigned(c.ok) {
				reject(n, "sync.Pool checkout requires stable owner and status bindings")
				return true
			}
			return false
		}
		if x := p.moves[n]; x != nil {
			moved.Add(x)
			events[n] = nil
			if c := p.gets[x.Defn]; c.pool == nil {
				as, ok := x.Defn.(*ir.AssignStmt)
				if !ok || as.X != x || !as.Def || !recordDecl(as, x) || as.Y == nil || x.Addrtaken() || ir.Reassigned(x) || localCell(fn, x, as.Y) == nil {
					reject(n, "sync.Pool.Put requires fresh storage or a checked Get")
					return true
				}
			} else if c.pool.factory == nil {
				reads = append(reads, presenceRead{n, x})
			}
			return false
		}
		if as, ok := n.(*ir.AssignStmt); ok {
			if x, ok := as.X.(*ir.Name); ok && p.owners.Has(x) && as == x.Defn {
				if as.Y == nil {
					reject(as, "sync.Pool.Put requires a non-nil owner")
					return true
				}
				return w.visit(as.Y)
			}
		}
		if x := cellProjection(n); p.owners.Has(x) {
			if c := p.gets[x.Defn]; c.pool != nil && c.pool.factory == nil {
				reads = append(reads, presenceRead{n, x})
			}
			return false
		}
		if x, ok := nilOperand(n).(*ir.Name); ok && p.owners.Has(x) {
			return false
		}
		if x, ok := n.(*ir.Name); ok && p.gets[x.Defn].pool != nil && arrayArgument(x, w.parent, w.grand, w.outer) {
			if p.gets[x.Defn].pool.factory == nil {
				reads = append(reads, presenceRead{w.parent, x})
			}
			return false
		}
		if x, ok := n.(*ir.Name); ok && p.owners.Has(x.Canonical()) {
			reject(n, "sync.Pool owner cannot be aliased or escape before transfer")
			return true
		}
		if a, ok := n.(*ir.AddrExpr); ok && p.owners.Has(cellProjection(ir.OuterValue(a.X))) {
			reject(n, "sync.Pool owner cannot have an outstanding address")
			return true
		}
		if poolType(n.Type()) || n.Type() != nil && n.Type().IsPtr() && poolType(n.Type().Elem()) {
			reject(n, "sync.Pool requires a direct operation on stable storage")
			return true
		}
		return w.children(n)
	}
	for _, n := range fn.Body {
		if w.visit(n) {
			return
		}
	}
	if len(moved) == 0 && len(reads) == 0 {
		return
	}
	g := newForwardGraph()
	g.forward.events = events
	for x := range moved {
		g.uses[x] = nil
	}
	reads.attach(g)
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	for site, at := range events {
		if !g.valid || at == nil || g.forward.stmt[at] != site {
			reject(site, "sync.Pool.Put requires a complete transfer path")
			return
		}
	}
	for x := range moved {
		if conflict := g.liveTransfer(x, x.Defn, p.moves); conflict != nil {
			reject(conflict, "sync.Pool owner remains live after Put")
			return
		}
	}
	for _, r := range reads {
		if !guardedResult(g, entry, r.site, r.name, p.gets[r.name.Defn].ok) {
			reject(r.site, "sync.Pool.Get may be empty; check the result before use")
			return
		}
	}
}

// Only typed copies and zeroing run under the lock. Receiver lookup,
// assertions and ownership checks are complete before this point. The
// resulting critical sections go through the normal mutex audit.
func (p *poolPlan) rewrite(fn *ir.Func) {
	// Package initialization must remain a sequence of assignments.
	fn.Body = slices.DeleteFunc(fn.Body, func(n ir.Node) bool { return p.defs[n] })

	var visit func(ir.Node) ir.Node
	visit = func(n ir.Node) ir.Node {
		if p.defs[n] || p.moves[n] != nil || p.gets[n].pool != nil {
			return n
		}
		if s, ok := n.(*ir.SliceExpr); ok {
			if x, ok := s.X.(*ir.Name); ok && p.gets[x.Defn].pool != nil {
				addr := ir.NewAddrExpr(s.Pos(), x)
				addr.SetImplicit(true)
				s.X = typecheck.Expr(addr)
			}
		}
		if x := cellProjection(n); x != nil && p.gets[x.Defn].pool != nil {
			return projectCell(n, x)
		}
		if x, ok := nilOperand(n).(*ir.Name); ok && p.owners.Has(x) {
			c := p.gets[x.Defn]
			if c.pool == nil || c.pool.factory != nil {
				return typecheck.Expr(ir.NewBool(n.Pos(), n.Op() == ir.ONE))
			}
			if n.Op() == ir.ONE {
				return c.ok
			}
			return typecheck.Expr(ir.NewUnaryExpr(n.Pos(), ir.ONOT, c.ok))
		}
		ir.EditChildrenWithHidden(n, visit)
		return n
	}
	for i, n := range fn.Body {
		fn.Body[i] = visit(n)
	}
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		pos := n.Pos()
		var body ir.Nodes
		assign := func(x, y ir.Node, def bool) {
			as := ir.NewAssignStmt(pos, x, y)
			if def {
				name := x.(*ir.Name)
				as.Def = true
				name.Defn = as
				as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, name))
			}
			body.Append(typecheck.Stmt(as))
		}
		if s := p.puts[n]; s != nil {
			x := p.moves[n]
			var value ir.Node = x
			if x.Type().IsPtr() {
				// Finish reading the outgoing owner before taking the lock.
				save := ir.NewAssignStmt(pos, nil, typecheck.Expr(ir.NewStarExpr(pos, x)))
				value = bindOwnerSlot(fn, save, s.elem)
				body.Append(typecheck.Stmt(save))
			}
			body.Append(publicationLock(s.guard, "Lock"))
			assign(s.value, value, false)
			if s.full != nil {
				assign(s.full, ir.NewBool(pos, true), false)
			}
			body.Append(publicationLock(s.guard, "Unlock"))
		} else if c := p.gets[n]; c.pool != nil {
			s := c.pool
			body.Append(publicationLock(s.guard, "Lock"))
			assign(c.owner, s.value, true)
			assign(s.value, ir.NewZero(pos, s.elem), false)
			if c.ok != nil {
				var status ir.Node = ir.NewBool(pos, true)
				if s.full != nil {
					status = s.full
				}
				assign(c.ok, status, true)
			}
			if s.full != nil {
				assign(s.full, ir.NewBool(pos, false), false)
			}
			body.Append(publicationLock(s.guard, "Unlock"))
		}
		return body
	})
}
