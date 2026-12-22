// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// localLifetimes identifies local allocations whose responsibility never
// leaves the declaring binding. A copy can extend the lifetime only when
// loan inference has proved its origin. An actual move, replacement or
// publication keeps the transfer's own cleanup protocol.
type localLifetimes struct {
	defs     map[*ir.Name]*ir.AssignStmt
	roots    map[*ir.Name]*ir.Name
	drops    map[ir.Node]*ir.Name
	branches map[ir.Node]*ir.IfStmt // original join for each candidate release
	// Source clear calls leave a reusable table. Only compiler-generated
	// clears discharge the allocation, including on exceptional exits.
	tables map[ir.Node]*ir.Name
}

// A local factory returns storage with no caller-visible alias. A relay
// or a field projection instead returns part of an existing obligation.
func (c *checker) localFactory(as *ir.AssignStmt) bool {
	call, ok := as.Y.(*ir.CallExpr)
	return ok && freshPointerCall(call, true) && !c.signals.owner(directTarget(call)) && relaySource(call) == nil && fieldGetter(call) == nil
}

func (c *checker) planLocalLifetimes() localLifetimes {
	var life localLifetimes
	for _, x := range c.fn.Dcl {
		if !c.independentSlot(x) || c.reborrows[x].root != nil {
			continue
		}
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || as.X != x || !as.Def || !declarationsOnly(as.Init()) {
			continue
		}
		switch t := x.Type(); {
		case pointer(t):
			if !c.localFactory(as) {
				continue
			}
		case localMapType(t):
			// Identity keys have their own ordering with the owners of
			// the keys. A boolean table of words needs no allocation.
			if identityMap(t) || t.Key().IsBoolean() && !t.Elem().IsPtr() || as.Y == nil || as.Y.Op() != ir.OMAKEMAP {
				continue
			}
		default:
			continue
		}
		if life.defs == nil {
			life.defs = make(map[*ir.Name]*ir.AssignStmt)
			life.roots = make(map[*ir.Name]*ir.Name)
		}
		life.defs[x], life.roots[x] = as, x
	}
	if len(life.defs) == 0 {
		return life
	}
	for x, l := range c.reborrows {
		if life.defs[l.root] == nil {
			continue
		}
		if !pointer(x.Type()) || !c.independentSlot(x) {
			delete(life.defs, l.root)
			continue
		}
		life.roots[x] = l.root
	}
	// A lookup can be separated from its presence test. The entry
	// and the status belong to the original table through that test.
	if c.ownerSlots != nil {
		for init := range c.ownerSlots.guards {
			if l := entrySource(init); l != nil {
				if m, ok := l.index.X.(*ir.Name); ok && life.defs[m] != nil {
					life.roots[l.value] = m
					if l.status != nil {
						life.roots[l.status] = m
					}
				}
			}
		}
	}
	// An address or slice can create another route to the allocation.
	// Leave these roots to the frame checker unless all uses stay in
	// the set of independently known bindings.
	var visit func(ir.Node, ir.Node, bool)
	visit = func(n, parent ir.Node, retained bool) {
		if x, ok := n.(*ir.Name); ok {
			if root := life.roots[x]; life.defs[root] != nil && (retained || !root.Type().IsMap() && !life.localUse(x, parent)) {
				delete(life.defs, root)
			}
			return
		}
		switch n := n.(type) {
		case *ir.ClosureExpr:
			for _, capture := range n.Func.ClosureVars {
				delete(life.defs, life.roots[capture.Canonical()])
			}
		case *ir.GoDeferStmt, *ir.SliceExpr, *ir.AddrExpr:
			retained = true
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool { visit(child, n, retained); return false })
	}
	visit(c.fn, nil, false)
	return life
}

func (life localLifetimes) localUse(x *ir.Name, parent ir.Node) bool {
	switch n := parent.(type) {
	case *ir.AssignStmt:
		if n.X == x {
			return n == x.Defn
		}
		dst, _ := n.X.(*ir.Name)
		return n.Y == x && dst != nil && dst.Defn == n && life.roots[dst] == life.roots[x]
	case *ir.CallExpr:
		if n.GoDefer || !frameBorrowArg(n, x) || !scalarResults(n.Fun.Type()) {
			return false
		}
		// An identity table can retain the address beyond this call.
		// The interprocedural key proof runs after drop planning. Keep
		// compatible owners in its ordered cleanup stack until then.
		for _, arg := range n.Args {
			if t := arg.Type(); t != nil && identityMap(t) && types.Identical(t.Key(), x.Type()) {
				return false
			}
		}
		return true
	}
	return allowedFrameUse(x, parent, nil)
}

func (life localLifetimes) validRelease(n ir.Node, x *ir.Name) bool {
	if x.Type().IsMap() {
		return life.tables[n] == x && mapRelease(n, x)
	}
	return staticFree(n, x, x.Type().Elem().Size())
}

// Reconstruct the obligations after all exceptional and cancellation
// edges have been inserted. A drop before another allocation can be
// out of order. No path may read the root or a loan after that drop,
// reach an exit with it live, or re-enter its declaration while live.
func (life localLifetimes) verify(body ir.Nodes) string {
	g := newForwardGraph()
	f := g.forward
	active := make(ir.NameSet)
	f.events = make(map[ir.Node]*flowPoint)
	for n, x := range life.drops {
		if life.defs[x] == nil || life.roots[x] != x || !life.validRelease(n, x) {
			return "invalid scheduled release"
		}
		f.events[n] = nil
		f.events[life.defs[x]] = nil
		active.Add(x)
	}
	// An initializer has a control-flow point too, but it is not a
	// statement boundary at which the planner can end a lifetime.
	scopes := make(map[*ir.Name]*lexicalScope, len(active))
	matched := 0
	new(lexicalScope).walk(body, func(n ir.Node, scope *lexicalScope) {
		if as, ok := n.(*ir.AssignStmt); ok {
			if x, ok := as.X.(*ir.Name); ok && active.Has(x) && life.defs[x] == as {
				scopes[x] = scope
			}
		}
		if x := life.drops[n]; x != nil {
			// An edge release may enter an if arm. It cannot enter
			// a loop, initializer, or unrelated lexical scope.
			if decl := scopes[x]; decl != nil && (decl == scope || scope.arm != nil && life.branches[n] == scope.arm && scope.parent == decl) {
				matched++
			}
		}
	})
	if matched != len(life.drops) {
		return "release outside the declaring statement list"
	}
	for x, root := range life.roots {
		if active.Has(root) {
			g.uses[x] = nil
		}
	}
	for n, x := range life.tables {
		if active.Has(x) {
			f.events[n] = nil
		}
	}
	// A hidden free is not a control-flow statement. It cannot
	// discharge an obligation, even when its arguments look correct.
	ir.VisitList(body, func(n ir.Node) {
		if call, ok := n.(*ir.CallExpr); ok && borrowRuntimeCall(call) == "ownershipFree" && len(call.Args) > 0 {
			if x, ok := call.Args[0].(*ir.Name); ok && active.Has(life.roots[x]) {
				f.events[n] = nil
			}
		}
	})
	entry := g.list(body, new(flowPoint), flowTargets{})
	if !g.valid {
		return "unknown control flow"
	}
	for n, p := range f.events {
		if p == nil || f.stmt[p] != n {
			return "missing or nested lifetime event"
		}
	}
	order := make(dropOrder)
	return verifyObligationsFunc(f, entry, "outstanding allocation at exit", dropState.equal, func(p *flowPoint, s *dropState) string {
		stmt := f.stmt[p]
		if as, ok := stmt.(*ir.AssignStmt); ok {
			x, _ := as.X.(*ir.Name)
			if active.Has(x) && (life.defs[x] != as || !s.push(order, x)) {
				return "invalid local acquisition"
			}
		}
		for _, use := range p.uses {
			if !s.contains(order, life.roots[use.root]) {
				return "access outside local lifetime"
			}
		}
		x := life.tables[stmt]
		if call, ok := stmt.(*ir.CallExpr); ok && borrowRuntimeCall(call) == "ownershipFree" && len(call.Args) > 0 {
			x, _ = call.Args[0].(*ir.Name)
		}
		if root := life.roots[x]; active.Has(root) && (x != root || !life.validRelease(stmt, x) || !s.release(order, x, life.drops[stmt])) {
			return "invalid local release"
		}
		return ""
	})
}
