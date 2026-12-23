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
	main  *ir.Func
	tasks *taskChecks
	jumps bool
	roots localRecords
	loans map[recordPlace]map[*ir.GoDeferStmt]bool
	waits map[*ir.Name]ir.Node
}

// A later store can connect two earlier declarations. Find the connected
// component of each captured name before projecting any of the uses.
func sharedRecordNames(main *ir.Func, workers workerRoots) ir.NameSet {
	var seen ir.NameSet
	var work []*ir.Name
	add := func(x *ir.Name) {
		if !seen.Has(x) {
			seen.Add(x)
			work = append(work, x)
		}
	}
	for fn := range workers {
		for _, v := range fn.ClosureVars {
			if x := v.Canonical(); x.Curfn == main && recordOperand(x.Type()) {
				add(x)
			}
		}
	}
	if len(work) == 0 {
		return nil
	}
	edges := make(map[*ir.Name][]*ir.Name)
	for _, stmt := range main.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.X == nil || as.Y == nil || !recordOperand(as.Y.Type()) {
			continue
		}
		x := recordBase(as.X)
		if x == nil || x.Curfn != main || !recordOperand(x.Type()) {
			continue
		}
		ir.Visit(as.Y, func(n ir.Node) {
			if y, ok := n.(*ir.Name); ok && y != x && y.Curfn == main && recordOperand(y.Type()) {
				edges[x] = append(edges[x], y)
				edges[y] = append(edges[y], x)
			}
		})
	}
	for len(work) > 0 {
		x := work[0]
		work = work[1:]
		for _, y := range edges[x] {
			add(y)
		}
	}
	return seen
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
		main:  main,
		tasks: tasks,
		jumps: ir.Any(main, func(n ir.Node) bool { return n.Op() == ir.OGOTO }),
		roots: roots,
		loans: make(map[recordPlace]map[*ir.GoDeferStmt]bool),
		waits: make(map[*ir.Name]ir.Node),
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
	var body ir.Nodes
	edit := roots.sharedEditor(main, nil)
	for i, stmt := range main.Body {
		for _, w := range starts[i] {
			for _, fn := range uses[w.site] {
				for _, v := range fn.ClosureVars {
					if r := roots[v.Canonical()]; r != nil {
						roots[v] = r
					}
				}
				roots.projectShared(fn, func(n ir.Node) { g.borrow(n, w.site) })
			}
			if w.outer != nil {
				g.waits[tasks.launches[w.site]] = w.outer
			}
		}
		if ch := tasks.waits[stmt]; ch != nil {
			g.waits[ch] = stmt
		}
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !g.assign(as, needed, &body) {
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

// Loan the path, including each link used to reach the leaf. Use the
// identity of the receiver, so a write through a different pointer name
// still conflicts. Different fields of the same receiver remain disjoint.
func (g *recordGraph) borrow(n ir.Node, site *ir.GoDeferStmt) {
	for n != nil {
		if star, ok := n.(*ir.StarExpr); ok && star.Op() == ir.ODEREF {
			n = star.X
			continue
		}
		p := g.roots.place(n)
		if p.root != nil {
			p.root = p.root.Canonical()
		}
		if g.loans[p] == nil {
			g.loans[p] = make(map[*ir.GoDeferStmt]bool)
		}
		g.loans[p][site] = true
		n, _ = recordStep(n)
	}
}

func (g *recordGraph) release(p recordPlace, at ir.Node) bool {
	tasks := g.tasks
	for site := range g.loans[p] {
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
	delete(g.loans, p)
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

// Return the place to change. A write to an inline child replaces the
// value in its parent. Stop at a pointer edge: the pointee is one object
// no matter how many value copies contain that pointer.
func (g *recordGraph) destination(x ir.Node) (recordPlace, bool) {
	p := g.roots.place(x)
	if p.root != nil {
		return p, g.release(p, x)
	}
	recv, _ := recordStep(x)
	if recv != nil && recordType(recv.Type()) {
		if base, _ := recordStep(recv); base != nil {
			outer, ok := g.destination(recv)
			if !ok {
				return recordPlace{}, false
			}
			p.parent = p.parent.snapshot()
			outer.parent.children[outer.key] = p.parent
			return p, true
		}
	}
	return p, g.release(p, x)
}

// Handle only unconditional stores. A conditional update would need a
// join of graph states. Leave it visible to the read-only projection
// check so it cannot silently change the selected leaf.
func (g *recordGraph) assign(as *ir.AssignStmt, needed ir.NameSet, body *ir.Nodes) bool {
	fn := g.main
	x := recordLocal(fn, as)
	if as.Y == nil {
		if x == nil || !needed.Has(x) || !recordType(x.Type()) || !recordDecl(as, x) {
			return false
		}
		g.roots[x] = newRecord(nil, nil)
		return true
	}
	if as.X == nil || !types.IdenticalStrict(as.X.Type(), as.Y.Type()) {
		return false
	}
	var overwrite *localRecord
	if as.Def {
		if x == nil || !needed.Has(x) || x.Defn != as || !recordDecl(as, x) {
			return false
		}
	} else {
		if len(as.Init()) != 0 {
			return false
		}
		switch {
		case x != nil:
			if g.roots[x] == nil {
				return false
			}
		case as.X.Op() == ir.ODEREF && recordType(as.X.Type()):
			overwrite = g.roots.receiver(as.X)
			if overwrite == nil {
				return false
			}
		default:
			if p, _ := g.roots.parent(as.X); p == nil {
				return false
			}
		}
		if g.jumps {
			reject(as, "cannot jump across shared record replacements")
			return true
		}
	}
	// Evaluate all leaves with the old bindings before installing the
	// replacement. An indexed pointer keeps its original subscript.
	var init ir.Nodes
	var r *localRecord
	var slot *ir.Name
	if recordOperand(as.Y.Type()) {
		r = g.roots.sharedRecord(fn, as.Y, &init)
	} else {
		slot = sharedLeaf(fn, as.Y, &init)
	}
	if base.Errors() != 0 {
		return true
	}
	edit := g.roots.sharedEditor(fn, nil)
	for _, stmt := range init {
		body.Append(edit(stmt))
	}
	if overwrite != nil {
		// Keep this object's identity for all of its pointer aliases.
		// Every path through the object uses at least one of its fields.
		for p := range g.loans {
			if p.parent == overwrite && !g.release(p, as.X) {
				return true
			}
		}
		*overwrite = *r
		return true
	}
	p, ok := g.destination(as.X)
	if !ok {
		return true
	}
	switch {
	case p.root != nil:
		g.roots[p.root] = r
	case r != nil:
		p.parent.children[p.key] = r
	default:
		p.parent.fields[p.key] = slot
	}
	return true
}

func sharedLeaf(fn *ir.Func, v ir.Node, body *ir.Nodes) *ir.Name {
	t := v.Type()
	if !scalar(t) && !(pointer(t) && sharedField(t.Elem())) {
		reject(v, "unsupported shared record field")
		return nil
	}
	as := ir.NewAssignStmt(v.Pos(), nil, v)
	slot := bindOwnerSlot(fn, as, t)
	body.Append(typecheck.Stmt(as))
	return slot
}

func (roots localRecords) sharedRecord(fn *ir.Func, v ir.Node, body *ir.Nodes) *localRecord {
	if r := roots.receiver(v); r != nil {
		if !v.Type().IsPtr() {
			return r.snapshot()
		}
		return r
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

func (roots localRecords) projectShared(fn *ir.Func, borrow func(ir.Node)) {
	replaced := func(x *ir.Name) bool { return roots[x] != nil }
	fn.Dcl = slices.DeleteFunc(fn.Dcl, replaced)
	fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, replaced)
	ir.EditChildrenWithHidden(fn, roots.sharedEditor(fn, borrow))
}

func (roots localRecords) sharedEditor(fn *ir.Func, borrow func(ir.Node)) func(ir.Node) ir.Node {
	replaced := func(x *ir.Name) bool { return roots[x] != nil }
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		storageTargets(n, func(dst ir.Node) {
			if p, _ := roots.parent(dst); p != nil {
				reject(dst, "cannot replace a shared record field or take its address")
			}
		})
		if p, key := roots.parent(n); p != nil {
			slot := p.fields[key]
			if slot == nil || !types.IdenticalStrict(slot.Type(), n.Type()) {
				reject(n, "shared record requires an initialized field path")
				return n
			}
			if borrow != nil {
				borrow(n)
			}
			return captureLocal(fn, slot)
		}
		if x, ok := n.(*ir.Name); ok && replaced(x) {
			reject(n, "shared record requires a direct field path")
			return n
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	return edit
}
