// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A view has no release obligation. Its only definition copies a live
// slice header, adjusts the bounds or takes the address of one element.
// Restrict the source to a direct owner to avoid losing its identity.
func frameViewBinding(as *ir.AssignStmt) (dst, root *ir.Name) {
	if !as.Def || as.Y == nil || len(as.Y.Init()) != 0 {
		return nil, nil
	}
	dst, ok := as.X.(*ir.Name)
	if !ok || dst.Defn != as || dst.Class != ir.PAUTO || dst.AutoTemp() || dst.Addrtaken() || dst.IsClosureVar() {
		return nil, nil
	}
	if pointer(dst.Type()) {
		addr, ok := as.Y.(*ir.AddrExpr)
		if !ok || addr.Op() != ir.OADDR {
			return nil, nil
		}
		idx, ok := addr.X.(*ir.IndexExpr)
		if !ok || idx.Op() != ir.OINDEX || !scalar(idx.Type()) || len(idx.Init()) != 0 {
			return nil, nil
		}
		root, ok := idx.X.(*ir.Name)
		if !ok || !view(root.Type()) || root.Curfn != dst.Curfn {
			return nil, nil
		}
		return dst, root
	}
	if !view(dst.Type()) {
		return nil, nil
	}
	src := as.Y
	switch v := src.(type) {
	case *ir.SliceExpr:
		src = v.X
	case *ir.CallExpr:
		// The call audit separately verifies the exact callee, source,
		// destination and projected bounds recorded by the front end.
		if x := viewSource(v); x != nil {
			src = x
		}
	}
	root, ok = src.(*ir.Name)
	if !ok || !view(root.Type()) || root.Curfn != dst.Curfn || root == dst {
		return nil, nil
	}
	return dst, root
}

// Discover the actual view definitions in the lowered function. The
// earlier backward analysis only decides which loans to admit at source.
func (a *fixedAudit) findViews(fn *ir.Func) {
	ir.VisitList(fn.Body, func(n ir.Node) {
		if as, ok := n.(*ir.AssignStmt); ok {
			dst, root := frameViewBinding(as)
			if a.owners[root].def != nil {
				if a.views == nil {
					a.views = make(map[*ir.Name]*ir.Name)
				}
				a.views[dst] = root
			}
		}
	})
}

func (a *fixedAudit) viewSource(n, parent ir.Node) bool {
	as, ok := parent.(*ir.AssignStmt)
	if !ok || as.Y != n {
		return false
	}
	p, root := frameViewBinding(as)
	return root != nil && a.views[p] == root
}

// Starting at entry and after every invalidation, look for a use
// reachable without a new definition. An append can read a view as a
// source before it replaces the backing array, so start on its outgoing
// edge. The ordinary frame audit checks the owner is live at definition.
func (a *fixedAudit) verifyViews(fn *ir.Func) {
	if len(a.views) == 0 || a.problem != "" {
		return
	}
	f := forwardFlow{stmt: make(map[*flowPoint]ir.Node), next: make(map[*flowPoint][]*flowPoint)}
	g := flowGraph{valid: true, uses: make(map[*ir.Name][]*flowPoint), forward: &f}
	for v := range a.views {
		g.uses[v] = nil
	}
	entry := g.list(fn.Body, nil, flowTargets{})
	if !g.valid {
		a.fail(fn, "unknown control flow for slice view")
		return
	}
	for v, root := range a.views {
		if a.statements[v.Defn] == nil {
			a.fail(v, "missing view declaration")
			return
		}
		work := []*flowPoint{entry}
		for p, n := range f.stmt {
			if p.grow == root || p.def == root || a.free(n, root) {
				work = append(work, f.next[p]...)
			}
		}
		for len(work) > 0 {
			p := work[len(work)-1]
			work = work[:len(work)-1]
			if p == nil || p.seen == v || p.def == v {
				continue
			}
			p.seen = v
			for _, use := range p.uses {
				if use.root == v {
					a.fail(v, "slice view used outside its backing allocation lifetime")
					return
				}
			}
			work = append(work, f.next[p]...)
		}
	}
}
