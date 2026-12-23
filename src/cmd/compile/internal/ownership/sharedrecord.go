// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// The graph models bindings, not allocations. A worker borrows each
// binding on its path at launch. Only the selected leaf crosses the
// boundary. Its storage still needs the ordinary guard and join proofs.
type recordGraph struct {
	main        *ir.Func
	tasks       *taskChecks
	jumps       bool
	conditional bool
	budget      int // remaining IR nodes for projecting conditional paths
	roots       localRecords
	loans       map[recordPlace]*recordLoan
	waits       map[*ir.Name]ir.Node
}

// A later store can connect two earlier declarations. Find the connected
// component of each captured name before projecting any of the uses.
func sharedRecordNames(main *ir.Func, workers workerRoots) ir.NameSet {
	var seen ir.NameSet
	// A worker may capture a saved leaf without capturing the parent.
	// Follow declaration copies and slices to discover its record. The
	// alias check later verifies that these bindings remain stable.
	var traced ir.NameSet
	for fn := range workers {
		for _, v := range fn.ClosureVars {
			for x := v.Canonical(); x != nil && x.Curfn == main && !traced.Has(x); x = leafSource(x) {
				traced.Add(x)
				if recordOperand(x.Type()) {
					seen.Add(x)
					break
				}
			}
		}
	}
	return connectedRecords(main, seen)
}

// Include every binding that can reach a selected record, even through
// a store that follows its declaration. Parallel destinations form one
// component because all their addresses precede every store.
func connectedRecords(main *ir.Func, seen ir.NameSet) ir.NameSet {
	if len(seen) == 0 {
		return nil
	}
	work := slices.Collect(maps.Keys(seen))
	edges := make(map[*ir.Name][]*ir.Name)
	connect := func(x, y *ir.Name) {
		if y != nil && y != x && y.Curfn == main && recordOperand(y.Type()) {
			edges[x] = append(edges[x], y)
			edges[y] = append(edges[y], x)
		}
	}
	connectBindings := func(stmt ir.Node) {
		lhs, rhs := recordBindings(stmt)
		var first *ir.Name
		for i, dst := range lhs {
			x := recordBase(dst)
			if x == nil || x.Curfn != main || !recordOperand(x.Type()) {
				continue
			}
			// All destinations of a parallel assignment must be staged
			// together, even when their old graphs are disjoint.
			if first == nil {
				first = x
			}
			connect(first, x)
			if y := rhs[i]; y != nil && recordOperand(y.Type()) {
				ir.Visit(y, func(n ir.Node) {
					if name, ok := n.(*ir.Name); ok {
						connect(x, name)
					}
				})
			}
		}
	}
	var connectList func(ir.Nodes)
	connectList = func(list ir.Nodes) {
		for _, stmt := range recordArm(list) {
			if branch, ok := stmt.(*ir.IfStmt); ok && len(branch.Init()) == 0 {
				connectList(branch.Body)
				connectList(branch.Else)
			} else {
				connectBindings(stmt)
			}
		}
	}
	connectList(main.Body)
	for len(work) > 0 {
		x := work[0]
		work = work[1:]
		for _, y := range edges[x] {
			if !seen.Has(y) {
				seen.Add(y)
				work = append(work, y)
			}
		}
	}
	return seen
}

func leafSource(x *ir.Name) *ir.Name {
	if !view(x.Type()) && !pointer(x.Type()) {
		return nil
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != x {
		return nil
	}
	if addr, ok := as.Y.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR {
		outer := ir.OuterValue(addr.X)
		if s := sharedSliceOperand(outer); s != nil {
			return recordBase(unslice(s))
		}
		return cellProjection(outer)
	}
	return recordBase(unslice(as.Y))
}

func unslice(n ir.Node) ir.Node {
	for {
		s, ok := n.(*ir.SliceExpr)
		if !ok {
			return n
		}
		n = s.X
	}
}

func recordBase(x ir.Node) *ir.Name {
	for x != nil {
		if n, ok := x.(*ir.Name); ok {
			return n
		}
		if star, ok := x.(*ir.StarExpr); ok && star.Op() == ir.ODEREF {
			x = star.X
			continue
		}
		x, _ = recordStep(x)
	}
	return nil
}

// Resolve every registered descendant against its root's launch, before
// advancing the graph to the next statement in main.
func (tasks *taskChecks) splitSharedRecords(pkg *ir.Package, main *ir.Func, workers workerRoots) bool {
	needed := sharedRecordNames(main, workers)
	if len(needed) == 0 {
		return true
	}
	roots := make(localRecords)
	g := recordGraph{
		main:   main,
		budget: 8 * recordCost(main),
		tasks:  tasks,
		jumps:  ir.Any(main, func(n ir.Node) bool { return n.Op() == ir.OGOTO }),
		roots:  roots,
		loans:  make(map[recordPlace]*recordLoan),
		waits:  make(map[*ir.Name]ir.Node),
	}
	uses := make(map[*ir.GoDeferStmt][]*ir.Func)
	for _, fn := range pkg.Funcs {
		captured := false
		for _, v := range fn.ClosureVars {
			if !needed.Has(v.Canonical()) {
				continue
			}
			if !workers.captures(fn, v) || v.Addrtaken() {
				reject(v, "shared record requires a joined worker capture")
				return false
			}
			captured = true
		}
		if captured {
			g.budget += 8 * recordCost(fn)
			site := workers[fn].root
			uses[site] = append(uses[site], fn)
		}
	}
	starts := make(map[int][]workerStart)
	for i, w := range tasks.workerStarts(main.Body) {
		if len(uses[w.site]) != 0 {
			starts[i] = append(starts[i], w)
		}
	}
	return g.lower(needed, func(i int, stmt ir.Node) {
		for _, w := range starts[i] {
			for _, fn := range uses[w.site] {
				for _, v := range fn.ClosureVars {
					if r := roots[v.Canonical()]; r != nil {
						roots[v] = r
					}
				}
				g.projectShared(fn, w.site)
			}
			if w.outer != nil {
				g.waits[tasks.launches[w.site]] = w.outer
			}
		}
		if ch := tasks.waits[stmt]; ch != nil {
			g.waits[ch] = stmt
		}
	})
}

// A literal can link independently declared records. A later store can
// do the same when the source is still used after the store. Both need
// the binding graph: a move tree loses the second incoming path.
// This pass only selects candidates. Every edge and use must still be
// proved in statement order by the same lowering as a joined graph.
func privateGraphRoots(fn *ir.Func) ir.NameSet {
	var seeds, linked ir.NameSet
	for _, stmt := range fn.Body {
		if len(linked) != 0 {
			ir.Visit(stmt, func(n ir.Node) {
				if x, ok := n.(*ir.Name); ok && linked.Has(x) {
					seeds.Add(x)
					delete(linked, x)
				}
			})
		}
		lhs, rhs := recordBindings(stmt)
		for i, v := range rhs {
			if v == nil || v.Type() == nil || !v.Type().IsPtr() || !recordOperand(v.Type()) {
				continue
			}
			if x, ok := v.(*ir.Name); ok {
				// A single direct store has no competing destinations.
				// Parallel moves still need the full transfer proof.
				if len(lhs) == 1 && x.Curfn == fn && x.Class == ir.PAUTO {
					if base, _ := recordStep(lhs[i]); base != nil && base.Op() == ir.ONAME && base != x {
						linked.Add(x)
					}
				}
				continue
			}
			if v.Op() != ir.OPTRLIT || !recordAllocation(fn, v) {
				continue
			}
			x, ok := lhs[i].(*ir.Name)
			if !ok || x.Curfn != fn || x.Class != ir.PAUTO {
				continue
			}
			if ir.Any(v, func(n ir.Node) bool {
				field, ok := n.(*ir.StructKeyExpr)
				if !ok {
					return false
				}
				y, ok := field.Value.(*ir.Name)
				return ok && y.Curfn == fn && y.Type().IsPtr() && recordOperand(y.Type())
			}) {
				seeds.Add(x)
			}
		}
	}
	return seeds
}

func (tasks *taskChecks) splitPrivateGraphs(fn *ir.Func, captures map[*ir.Name]bool) {
	seeds := privateGraphRoots(fn)
	if len(seeds) == 0 || ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		return
	}
	needed := connectedRecords(fn, seeds)
	// Every root must have a declaration in this statement list.
	// Nested scopes and captures need their own lifetime boundaries.
	var declared ir.NameSet
	for _, stmt := range fn.Body {
		switch as := stmt.(type) {
		case *ir.AssignStmt:
			x := recordLocal(fn, as)
			if x != nil && needed.Has(x) && as.Def && x.Defn == as && recordDecl(as, x) && !captures[x] {
				declared.Add(x)
			}
		case *ir.AssignListStmt:
			if !freshDecls(fn, as) {
				continue
			}
			for _, dst := range as.Lhs {
				x := dst.(*ir.Name)
				if needed.Has(x) && !captures[x] {
					declared.Add(x)
				}
			}
		}
	}
	if len(declared) != len(needed) {
		return
	}
	g := recordGraph{main: fn, tasks: tasks, budget: 8 * recordCost(fn), roots: make(localRecords)}
	g.lower(needed, nil)
}

func (g *recordGraph) lower(needed ir.NameSet, before func(int, ir.Node)) bool {
	main, roots := g.main, g.roots
	var body ir.Nodes
	edit := g.editor(main, nil)
	for i, stmt := range main.Body {
		if before != nil {
			before(i, stmt)
		}
		if !g.update(stmt, needed, &body) {
			body.Append(edit(stmt))
		}
		if base.Errors() != 0 {
			return false
		}
	}
	main.Dcl = slices.DeleteFunc(main.Dcl, func(x *ir.Name) bool { return roots[x] != nil })
	main.Body = body
	return true
}

// A pointer dereference starts a new path at the pointee. Inline
// fields and array elements keep the enclosing location, even when
// updating a sibling makes the compiler copy their field table.
// Every prefix records all sites that traverse it, so replacing an
// aggregate requires the joins for every borrowed descendant.
type recordLoan struct {
	sites    map[*ir.GoDeferStmt]bool
	children map[recordKey]*recordLoan
}

// Only inline projections extend the enclosing loan. A named value
// or a dereference provides the anchor for the first field.
func inlineReceiver(base ir.Node) bool {
	return !base.Type().IsPtr() && base.Op() != ir.ONAME && base.Op() != ir.ODEREF
}

func (g *recordGraph) borrow(view recordProjection, n ir.Node, site *ir.GoDeferStmt) *recordLoan {
	if star, ok := n.(*ir.StarExpr); ok && star.Op() == ir.ODEREF {
		return g.borrow(view, star.X, site)
	}
	var parent *recordLoan
	base, key := recordStep(n)
	if base != nil {
		prefix := g.borrow(view, base, site)
		if inlineReceiver(base) {
			parent = prefix
		}
	}
	var loan *recordLoan
	if parent != nil {
		loan = parent.children[key]
		if loan == nil {
			if parent.children == nil {
				parent.children = make(map[recordKey]*recordLoan)
			}
			loan = new(recordLoan)
			parent.children[key] = loan
		}
	} else {
		p := view.place(n)
		if p.root != nil {
			p.root = p.root.Canonical()
		}
		loan = g.loans[p]
		if loan == nil {
			loan = new(recordLoan)
			g.loans[p] = loan
		}
	}
	if loan.sites == nil {
		loan.sites = make(map[*ir.GoDeferStmt]bool)
	}
	loan.sites[site] = true
	return loan
}

func (g *recordGraph) release(loan *recordLoan, at ir.Node) bool {
	if loan == nil {
		return true
	}
	tasks := g.tasks
	for site := range loan.sites {
		done := tasks.launches[site]
		wait := g.waits[done]
		if done == nil || wait == nil {
			reject(at, "cannot replace a shared record path before its workers join")
			return false
		}
		if tasks.recordWaits == nil {
			tasks.recordWaits = make(map[*ir.GoDeferStmt]ir.Node)
		}
		tasks.recordWaits[site] = wait
	}
	*loan = recordLoan{}
	return true
}

// Verify the exact drain again after lifting. A delegated wait does
// not restore access in main, even if the channel is the same.
func (tasks *taskChecks) verifyRecordWaits(main *ir.Func, joins channelJoins) bool {
	for site, wait := range tasks.recordWaits {
		end, ok := joins[site]
		if !ok || end.waiter != nil || end.at < 0 || end.at >= len(main.Body) || main.Body[end.at] != wait {
			return false
		}
	}
	return true
}

// A value copy preserves the current links. Inline children are shared
// until a write copies the path down to the destination. Pointer children
// always keep their identity. This keeps even recursive graphs finite.
func (r *localRecord) snapshot() *localRecord {
	return &localRecord{fields: maps.Clone(r.fields), children: maps.Clone(r.children)}
}

func sharedLeaf(fn *ir.Func, v ir.Node, body *ir.Nodes) *ir.Name {
	t := v.Type()
	if !scalar(t) && !view(t) && !(pointer(t) && sharedField(t.Elem())) {
		reject(v, "unsupported shared record field")
		return nil
	}
	as := ir.NewAssignStmt(v.Pos(), nil, v)
	slot := bindOwnerSlot(fn, as, t)
	body.Append(typecheck.Stmt(as))
	return slot
}

func (roots localRecords) sharedRecord(fn *ir.Func, v ir.Node, body *ir.Nodes) *localRecord {
	if v.Type().IsPtr() {
		if r := roots.get(roots.place(v)); r != nil {
			return r
		}
	} else if r := roots.receiver(v); r != nil {
		return r.snapshot()
	}
	if !recordLiteralValue(v) && !recordAllocation(fn, v) {
		reject(v, "shared record requires a literal or a known record")
		return nil
	}
	r := newRecord(nil, nil)
	for key, elt := range recordElements(fn, v) {
		if recordOperand(elt.Type()) {
			r.children[key] = roots.sharedRecord(fn, elt, body)
		} else {
			r.fields[key] = sharedLeaf(fn, elt, body)
		}
	}
	return r
}

func (g *recordGraph) projectShared(fn *ir.Func, site *ir.GoDeferStmt) {
	roots := g.roots
	replaced := func(x *ir.Name) bool { return roots[x] != nil }
	fn.Dcl = slices.DeleteFunc(fn.Dcl, replaced)
	fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, replaced)
	view := recordProjection{roots: roots, borrows: make(map[*ir.Name]*recordBorrow)}
	ir.EditChildrenWithHidden(fn, g.project(fn, site, view))
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return view.borrows[x] != nil })
}

func (g *recordGraph) editor(fn *ir.Func, site *ir.GoDeferStmt) func(ir.Node) ir.Node {
	return g.project(fn, site, recordProjection{roots: g.roots})
}

func (g *recordGraph) project(fn *ir.Func, site *ir.GoDeferStmt, view recordProjection) func(ir.Node) ir.Node {
	roots := g.roots
	replaced := func(x *ir.Name) bool { return roots[x] != nil }
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if g.conditional && view.choices == nil {
			// Split only the predicate. Keep the initializer, loop back
			// edge, launch sites and cancellation paths in their original
			// positions. Each reachable arm borrows its complete path.
			var cond ir.Node
			switch stmt := n.(type) {
			case *ir.IfStmt:
				cond = stmt.Cond
			case *ir.ForStmt:
				cond = stmt.Cond
			}
			if cond != nil && view.choiceOperand(cond) != nil {
				ir.EditChildrenWithHidden(n, func(child ir.Node) ir.Node {
					if child == cond {
						return g.condition(fn, site, view, child)
					}
					return edit(child)
				})
				return n
			}
			if len(n.Init()) != 0 {
				if decl := g.declaration(fn, site, view, n); decl != nil {
					return decl
				}
			}
			// Only a statement may be replaced by a block. A result
			// call nested inside another expression stays at its use.
			if target := directTarget(n); target != nil && target.Type().NumResults() == 0 && !n.(*ir.CallExpr).GoDefer && view.choiceOperand(n) != nil {
				if body := g.stageReads(fn, site, view, n); body != nil {
					return body
				}
			}
			if test := view.choiceTest(n); test != nil {
				return g.dispatch(fn, site, view, n, test)
			}
		}
		storageTargets(n, func(dst ir.Node) {
			if p, _ := view.parent(dst); p != nil {
				reject(dst, "cannot replace a shared record field or take its address")
			}
		})
		if p, key := view.parent(n); p != nil {
			slot := p.fields[key]
			if slot == nil || !types.IdenticalStrict(slot.Type(), n.Type()) {
				reject(n, "shared record requires an initialized field path")
				return n
			}
			if site != nil {
				g.borrow(view, n, site)
			}
			return captureLocal(fn, slot)
		}
		if x, ok := n.(*ir.Name); ok {
			if b := view.borrow(x); b != nil && b.local != nil {
				return b.local
			}
			if replaced(x) {
				reject(n, "shared record requires a direct field path")
				return n
			}
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	return edit
}
