// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Copying a pointer or slice preserves its current target. Capturing the
// variable instead observes the binding for the lifetime of the worker.
// Give each unconditional replacement a distinct name only if every
// worker that can see the old binding has joined before the store.
// The cell and guard passes still check the underlying storage together.
type sharedBinding struct {
	current *ir.Name
	readers map[*ir.GoDeferStmt]bool
}

func (tasks *taskChecks) splitSharedBindings(pkg *ir.Package, main *ir.Func, workers workerRoots) bool {
	plan := planSharedBindings(main)
	if len(plan.stores) == 0 {
		return true
	}
	slots, uses := plan.captures(pkg, main, workers)
	if len(slots) == 0 {
		return true
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if x, ok := n.(*ir.Name); ok {
			if b := slots[x]; b != nil {
				return b.current
			}
			return x
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	order := tasks.borrowOrder(main)
	body := make(ir.Nodes, 0, len(main.Body))
	for i, stmt := range main.Body {
		for _, w := range order.advance(i, stmt) {
			for _, v := range uses[w.site] {
				x := v.Canonical()
				b := slots[x]
				if b == nil {
					continue
				}
				if b.readers == nil {
					b.readers = make(map[*ir.GoDeferStmt]bool)
				}
				b.readers[w.site] = true
				v.Defn = b.current
				v.SetSym(b.current.Sym())
				if v.Outer == x {
					v.Outer = b.current
				}
			}
			delete(uses, w.site)
		}
		decls, planned := plan.stores[stmt]
		if !planned {
			body.Append(edit(stmt))
			continue
		}
		lhs, rhs := recordBindings(stmt)
		if slots[lhs[0].(*ir.Name)] == nil {
			body.Append(edit(stmt))
			continue
		}

		// A store group has only direct local destinations. Resolve all
		// operands against the incoming versions before publishing any
		// replacement, even for repeated destinations and cycles.
		for i, dst := range lhs {
			b := slots[dst.(*ir.Name)]
			if !order.release(b.readers) {
				reject(stmt, "cannot reassign a captured borrow before its workers join")
				return false
			}
			rhs[i] = edit(rhs[i])
		}
		for i, dst := range lhs {
			x := dst.(*ir.Name)
			as, ok := stmt.(*ir.AssignStmt)
			if ok {
				as.Y = rhs[i]
			} else {
				as = ir.NewAssignStmt(stmt.Pos(), x, rhs[i])
				as.SetTypecheck(1)
			}
			if decl := decls[x]; decl != nil {
				as.Def, x.Defn = true, as
				as.SetInit(ir.Nodes{decl})
			} else {
				b := slots[x]
				b.readers = nil
				b.current = bindOwnerSlot(main, as, x.Type())
			}
			body.Append(as)
		}
	}
	main.Body = body
	if len(uses) != 0 {
		reject(main, "cannot identify the launch of a captured borrow")
		return false
	}
	return true
}

// Co-assigned names must be versioned together. In particular, a
// captured header can trade places with an uncaptured one and the
// latter may in turn participate in another parallel assignment.
type sharedBindings struct {
	targets ir.NameSet
	stores  map[ir.Node]map[*ir.Name]*ir.Decl
	peers   map[*ir.Name][]*ir.Name
}

func planSharedBindings(fn *ir.Func) *sharedBindings {
	p := &sharedBindings{
		stores: make(map[ir.Node]map[*ir.Name]*ir.Decl),
		peers:  make(map[*ir.Name][]*ir.Name),
	}
	for _, stmt := range fn.Body {
		var decls map[*ir.Name]*ir.Decl
		switch as := stmt.(type) {
		case *ir.AssignStmt:
			if as.Op() != ir.OAS || as.Def || len(as.Init()) != 0 {
				continue
			}
		case *ir.AssignListStmt:
			var ok bool
			if decls, ok = assignmentDecls(fn, as); !ok {
				continue
			}
		default:
			continue
		}
		lhs, rhs := recordBindings(stmt)
		if !reborrowGroup(fn, lhs, rhs) {
			continue
		}
		p.stores[stmt] = decls
		first := lhs[0].(*ir.Name)
		for i, dst := range lhs {
			x := dst.(*ir.Name)
			p.targets.Add(x)
			if i != 0 {
				p.peers[first] = append(p.peers[first], x)
				p.peers[x] = append(p.peers[x], first)
			}
		}
	}
	return p
}

// Keep only bindings whose complete set of uses can be versioned.
func (p *sharedBindings) captures(pkg *ir.Package, main *ir.Func, workers workerRoots) (map[*ir.Name]*sharedBinding, map[*ir.GoDeferStmt][]*ir.Name) {
	// A closure outside the registered tree can observe a future
	// assignment. Every descendant of a root sees the same binding.
	uses := make(map[*ir.GoDeferStmt][]*ir.Name)
	var captured []*ir.Name
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			x := v.Canonical()
			if !p.targets.Has(x) {
				continue
			}
			if !workers.captures(fn, v) || v.Addrtaken() {
				delete(p.targets, x)
				continue
			}
			captured = append(captured, x)
			site := workers[fn].root
			uses[site] = append(uses[site], v)
		}
	}
	if len(captured) == 0 {
		return nil, nil
	}

	// Each use must have a unique reaching definition. Exclude jumps,
	// nested stores and writes by workers. Writing through a binding
	// is a separate operation.
	var top ir.Node
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		if n.Op() == ir.OGOTO {
			return true
		}
		storageTargets(n, func(dst ir.Node) {
			x, ok := dst.(*ir.Name)
			if !ok || !p.targets.Has(x.Canonical()) {
				return
			}
			if n == top {
				if _, ok := p.stores[n]; ok {
					return
				}
				if as, ok := n.(*ir.AssignStmt); ok && as.Def && x.Defn == as && as.X == x && as.Y != nil && recordDecl(as, x) {
					return
				}
			}
			delete(p.targets, x.Canonical())
		})
		return ir.DoChildrenWithHidden(n, check)
	}
	for _, top = range main.Body {
		if check(top) {
			return nil, nil
		}
	}
	top = nil
	for fn := range workers {
		if check(fn) {
			return nil, nil
		}
	}
	return p.components(captured), uses
}

func (p *sharedBindings) components(captured []*ir.Name) map[*ir.Name]*sharedBinding {
	// The edges are symmetric. A single excluded name disqualifies
	// the whole connected component, including its other stores.
	slots := make(map[*ir.Name]*sharedBinding)
	visitComponents(captured, p.peers, func(x *ir.Name) *ir.Name { return x }, func(group []*ir.Name, _ bool) {
		for _, x := range group {
			if !p.targets.Has(x) {
				return
			}
		}
		for _, x := range group {
			slots[x] = &sharedBinding{current: x}
		}
	})
	return slots
}

// Keep allocations and transfers on their original cleanup paths.
// A tuple call must also retain its single evaluation.
func reborrowGroup(fn *ir.Func, lhs, rhs ir.Nodes) bool {
	for i, dst := range lhs {
		x, ok := dst.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || !assignmentName(fn, x) || x.Addrtaken() ||
			!view(x.Type()) && !pointer(x.Type()) || !sharedField(x.Type().Elem()) {
			return false
		}
		v := rhs[i]
		if v == nil || v.Type() != x.Type() {
			return false
		}
		switch v.Op() {
		case ir.OADDR:
			if sharedProjection(ir.OuterValue(v.(*ir.AddrExpr).X)) == nil {
				return false
			}
		case ir.ONAME, ir.OSLICE, ir.OSLICE3:
		default:
			return false
		}
	}
	return len(lhs) != 0
}
