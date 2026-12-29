// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Copy a pointer payload only if its entire lifetime is visible. A
// projection may initialize the object before publication. No alias,
// address or later write may observe that a reader got a copy.
func (p *mapPlan) checkInputs(fn *ir.Func) {
	if len(p.inputs) == 0 {
		return
	}
	var uses []publicationUse
	for _, x := range fn.ClosureVars {
		if p.inputs.Has(x.Canonical()) {
			reject(x, "sync.Map input cannot have a captured alias")
			return
		}
	}
	var inspect func(ir.Node) bool
	inspect = func(n ir.Node) bool {
		if x := cellProjection(n); p.inputs.Has(x) {
			return false
		}
		switch n := n.(type) {
		case *ir.Name:
			if p.inputs.Has(n) {
				reject(n, "sync.Map input cannot escape or be aliased")
				return true
			}
		case *ir.AssignStmt:
			if x, ok := n.X.(*ir.Name); ok && p.inputs.Has(x) && x.Defn == n {
				return inspect(n.Y)
			}
		case *ir.CallExpr:
			if x := p.publish[n]; x != nil {
				// The other operands are a stable receiver and a checked
				// constant key. No argument can retain another alias.
				uses = append(uses, publicationUse{n, x, true})
				return false
			}
		}
		storageTargets(n, func(dst ir.Node) {
			if x := cellProjection(ir.OuterValue(dst)); p.inputs.Has(x) {
				if n.Op() == ir.OADDR {
					reject(dst, "sync.Map input cannot have an addressable alias")
					return
				}
				uses = append(uses, publicationUse{dst, x, false})
			}
		})
		return ir.DoChildrenWithHidden(n, inspect)
	}
	for _, stmt := range fn.Body {
		if inspect(stmt) {
			return
		}
	}
	if dst := mutablePublication(fn, uses); dst != nil {
		reject(dst, "sync.Map input must remain immutable after publication")
	}
}

type publicationUse struct {
	site    ir.Node
	root    *ir.Name
	publish bool
}

// Follow each published generation across all outgoing paths. A fresh
// allocation on the next iteration starts a new lifetime. Do not assume
// any evaluation order between events at the same point.
func mutablePublication(fn *ir.Func, uses []publicationUse) ir.Node {
	if len(uses) == 0 {
		return nil
	}
	sites := make(map[ir.Node]*flowPoint, len(uses))
	for _, u := range uses {
		sites[u.site] = nil
	}
	r := new(valueFlow).graph(fn, sites)
	type generation struct {
		at *flowPoint
		x  *ir.Name
	}
	var work []generation
	writes := make(map[generation]ir.Node)
	for _, u := range uses {
		at := sites[u.site]
		if r == nil || at == nil {
			return u.site
		}
		g := generation{at, u.root}
		if u.publish {
			work = append(work, g)
		} else {
			writes[g] = u.site
		}
	}
	seen := make(map[generation]bool)
	for len(work) > 0 {
		g := work[len(work)-1]
		work = work[:len(work)-1]
		if dst := writes[g]; dst != nil {
			return dst
		}
		if seen[g] || r.flow.stmt[g.at] == g.x.Defn {
			continue
		}
		seen[g] = true
		for _, next := range r.flow.next[g.at] {
			work = append(work, generation{next, g.x})
		}
	}
	return nil
}

// Bind both source results to one generation. A later mutation of the
// table cannot affect the captured payload or the proof of its presence.
func (p *mapPlan) results(fn *ir.Func) {
	ir.Visit(fn, func(n ir.Node) {
		as, ok := n.(*ir.AssignListStmt)
		if !ok || len(as.Rhs) != 2 || !freshBindings(fn, as) {
			return
		}
		call := resultInvocation(as.Rhs)
		a := p.calls[call]
		if a.cell == nil || call.Type() == nil || !call.Type().IsFuncArgStruct() {
			return
		}
		inner := resultCallInit(as.Rhs[0])
		if inner == nil || !inner.Def || !verifiedTemps(fn, call.Type().Fields(), inner, as.Rhs) {
			return
		}
		p.bindings[as] = call
		if ir.IsBlank(as.Lhs[0]) {
			return
		}
		x := as.Lhs[0].(*ir.Name)
		if ir.Reassigned(x) {
			reject(x, "sync.Map result requires an immutable binding")
			return
		}
		p.saved[x] = a.cell
		if a.op == "LoadOrStore" {
			p.always.Add(x)
		}
		if !ir.IsBlank(as.Lhs[1]) {
			flag := as.Lhs[1].(*ir.Name)
			if !ir.Reassigned(flag) {
				p.status[x] = flag
			}
		}
	})
	var reads presenceReads
	ir.Visit(fn, func(n ir.Node) {
		if test, ok := n.(*ir.TypeAssertExpr); ok && snapshotAssertion(test) {
			if x, ok := test.X.(*ir.Name); ok && p.saved[x] != nil {
				reads = append(reads, presenceRead{test, x})
			}
		}
	})
	if len(reads) == 0 {
		return
	}
	g, entry := reads.graph(fn)
	for _, r := range reads {
		test, x := r.site.(*ir.TypeAssertExpr), r.name
		c := p.saved[x]
		if !types.IdenticalStrict(test.Type(), c.payload) {
			continue
		}
		if p.always.Has(x) || guardedResult(g, entry, test, x, p.status[x]) {
			p.permitted[test] = true
		}
	}
}

// A successful second result or a non-nil first result establishes
// presence for this exact checkout. Callers verify immutable bindings.
func guardedResult(g *flowGraph, entry *flowPoint, site ir.Node, x, flag *ir.Name) bool {
	proves := func(n ir.Node, yes bool) bool {
		if flag != nil && n == flag {
			return yes
		}
		cmp, ok := n.(*ir.BinaryExpr)
		return ok && nilOperand(cmp) == x && (cmp.Op() == ir.ONE) == yes
	}
	points := g.forward.presence.sites[site]
	return g.valid && len(points) == 1 && g.forward.guardEdges(entry, points[0], x, false, proves, nil)
}

func (p *mapPlan) rewriteMap(fn *ir.Func, stmt ir.Node) ir.Node {
	var visit func(ir.Node) ir.Node
	visit = func(n ir.Node) ir.Node {
		pos := n.Pos()
		storageTargets(n, func(dst ir.Node) {
			if test, ok := projectionBase(ir.OuterValue(dst)).(*ir.TypeAssertExpr); ok && p.permitted[test] {
				reject(dst, "sync.Map pointee must remain immutable")
			}
		})
		if test, ok := projectionBase(n).(*ir.TypeAssertExpr); ok && p.permitted[test] {
			x := test.X.(*ir.Name)
			if p.saved[x].indirect {
				return projectCell(n, versionPart(x, 0))
			}
		}
		switch v := n.(type) {
		case *ir.AssignStmt:
			if x := syncDecl(fn, v, syncMapType); x != nil && p.maps[x] != nil {
				return typecheck.Stmt(ir.NewBlockStmt(pos, nil))
			}
		case *ir.AssignListStmt:
			if call := p.bindings[v]; call != nil {
				a := p.calls[call]
				load := ir.NewAssignStmt(pos, nil, p.lower(call, visit))
				var slot *ir.Name
				if ir.IsBlank(v.Lhs[0]) {
					slot = bindOwnerSlot(fn, load, a.cell.layout)
				} else {
					slot = v.Lhs[0].(*ir.Name)
					slot.SetType(a.cell.layout)
					slot.Defn = load
					load.X, load.Def = slot, true
					load.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, slot))
				}
				body := ir.Nodes{typecheck.Stmt(load)}
				if !ir.IsBlank(v.Lhs[1]) {
					flag := v.Lhs[1].(*ir.Name)
					as := ir.NewAssignStmt(pos, flag, versionPart(slot, 1))
					flag.Defn, as.Def = as, true
					as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, flag))
					body.Append(typecheck.Stmt(as))
				}
				return typecheck.Stmt(ir.NewBlockStmt(pos, body))
			}
		case *ir.BinaryExpr:
			if x, ok := nilOperand(v).(*ir.Name); ok && p.saved[x] != nil {
				if p.always.Has(x) {
					return typecheck.Expr(ir.NewBool(pos, v.Op() == ir.ONE))
				}
				flag := versionPart(x, 1)
				if v.Op() == ir.OEQ {
					return typecheck.Expr(ir.NewUnaryExpr(pos, ir.ONOT, flag))
				}
				return flag
			}
		case *ir.TypeAssertExpr:
			if x, ok := v.X.(*ir.Name); ok && p.saved[x] != nil {
				c := p.saved[x]
				if !p.permitted[v] || c.indirect {
					reject(n, "sync.Map assertion requires the stored type, a presence check and a read-only value")
					return n
				}
				result := versionPart(x, 0)
				if c.text != nil {
					return c.text.decode(result, c.payload)
				}
				return result
			}
		case *ir.Name:
			if p.saved[v.Canonical()] != nil {
				reject(n, "sync.Map result requires a local assertion or a nil comparison")
				return n
			}
		case *ir.CallExpr:
			if m := p.clear[v]; m != nil {
				if m.clear == nil {
					return typecheck.Stmt(ir.NewBlockStmt(pos, nil))
				}
				return typecheck.Call(pos, m.clear.Nname, nil, false)
			}
			if a := p.calls[v]; a.cell != nil {
				if v != stmt && (a.op == "Load" || a.op == "Swap" || a.op == "LoadOrStore") {
					reject(n, "sync.Map lookup requires a fresh value and status declaration")
					return n
				}
				return p.lower(v, visit)
			}
		}
		t := n.Type()
		if syncMapType(t) || t != nil && t.IsPtr() && syncMapType(t.Elem()) {
			reject(n, "sync.Map requires a direct operation on stable storage")
			return n
		}
		ir.EditChildrenWithHidden(n, visit)
		return n
	}
	return visit(stmt)
}
