// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// pointerLifetimes identifies local allocations whose responsibility never
// leaves the declaring binding. A copy can extend the lifetime only when
// loan inference has proved its origin. An actual move, replacement or
// publication keeps the transfer's own cleanup protocol.
type pointerLifetimes struct {
	defs  map[*ir.Name]*ir.AssignStmt
	roots map[*ir.Name]*ir.Name
	drops map[ir.Node]*ir.Name
}

func (c *checker) planPointerLifetimes() pointerLifetimes {
	var life pointerLifetimes
	for _, x := range c.fn.Dcl {
		if !pointer(x.Type()) || !c.independentSlot(x) || c.reborrows[x].root != nil {
			continue
		}
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || as.X != x || !as.Def || !declarationsOnly(as.Init()) {
			continue
		}
		call, ok := as.Y.(*ir.CallExpr)
		if !ok || !freshPointerCall(call, true) || c.signals.owner(directTarget(call)) || relaySource(call) != nil || fieldGetter(call) != nil {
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
	// An address or slice can create another route to the allocation.
	// Leave these roots to the frame checker unless all uses stay in
	// the set of independently known bindings.
	var visit func(ir.Node, ir.Node, bool)
	visit = func(n, parent ir.Node, retained bool) {
		if x, ok := n.(*ir.Name); ok {
			if root := life.roots[x]; life.defs[root] != nil && (retained || !life.localUse(x, parent)) {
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

func (life pointerLifetimes) localUse(x *ir.Name, parent ir.Node) bool {
	switch n := parent.(type) {
	case *ir.AssignStmt:
		if n.X == x {
			return n == x.Defn
		}
		dst, _ := n.X.(*ir.Name)
		return n.Y == x && dst != nil && dst.Defn == n && life.roots[dst] == life.roots[x]
	case *ir.CallExpr:
		return !n.GoDefer && frameBorrowArg(n, x) && scalarResults(n.Fun.Type())
	}
	return allowedFrameUse(x, parent, nil)
}

// Reconstruct the obligations after all exceptional and cancellation
// edges have been inserted. A drop before another allocation can be
// out of order. No path may read the root or a loan after that drop,
// reach an exit with it live, or re-enter its declaration while live.
func (life pointerLifetimes) verify(body ir.Nodes) string {
	g := newForwardGraph()
	f := g.forward
	active := make(ir.NameSet)
	f.events = make(map[ir.Node]*flowPoint)
	for n, x := range life.drops {
		if life.defs[x] == nil || life.roots[x] != x || !staticFree(n, x, x.Type().Elem().Size()) {
			return "invalid scheduled pointer release"
		}
		f.events[n] = nil
		f.events[life.defs[x]] = nil
		active.Add(x)
	}
	for x, root := range life.roots {
		if active.Has(root) {
			g.uses[x] = nil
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
			return "missing or nested pointer lifetime event"
		}
	}
	order := make(dropOrder)
	return verifyObligationsFunc(f, entry, "outstanding pointer at exit", dropState.equal, func(p *flowPoint, s *dropState) string {
		stmt := f.stmt[p]
		if as, ok := stmt.(*ir.AssignStmt); ok {
			x, _ := as.X.(*ir.Name)
			if active.Has(x) && (life.defs[x] != as || !s.push(order, x)) {
				return "invalid pointer acquisition"
			}
		}
		for _, use := range p.uses {
			if !s.contains(order, life.roots[use.root]) {
				return "access outside pointer lifetime"
			}
		}
		if call, ok := stmt.(*ir.CallExpr); ok && borrowRuntimeCall(call) == "ownershipFree" && len(call.Args) > 0 {
			x, _ := call.Args[0].(*ir.Name)
			if root := life.roots[x]; active.Has(root) && (x != root || !staticFree(call, x, x.Type().Elem().Size()) || !s.release(order, x, life.drops[stmt])) {
				return "invalid pointer release"
			}
		}
		return ""
	})
}
