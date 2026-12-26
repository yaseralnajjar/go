// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/escape"
	"cmd/compile/internal/ir"
)

func localNew(p *ir.Name) bool {
	as, ok := p.Defn.(*ir.AssignStmt)
	return ok && p.Class == ir.PAUTO && p.Type().IsPtr() && as.X == p && as.Y != nil && as.Y.Op() == ir.ONEW
}

// A table stores an address as a word. Ordinary escape analysis forces
// stored keys off a movable stack, but that happens after we have chosen
// the allocator and emitted drops. Propagate this storage requirement
// back through direct calls before checking any bodies. Imported functions
// already have escape tags. These facts can change placement only. The
// independent lifetime check still has to justify each retained reference.
func stableAddresses(pkg *ir.Package, funcs []*ir.Func, local map[*ir.Func]bool) ir.NameSet {
	// Only a defining new can change placement. Most packages need
	// no call graph, and a fresh result already has a stable address.
	var candidates ir.NameSet
	for _, fn := range funcs {
		for _, p := range fn.Dcl {
			if localNew(p) {
				candidates.Add(p)
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	var need ir.NameSet
	var queue []*ir.Name
	require := func(key ir.Node) {
		p, ok := key.(*ir.Name)
		if !ok || p.Class != ir.PPARAM && !candidates.Has(p) || need.Has(p) {
			return
		}
		need.Add(p)
		if p.Class == ir.PPARAM {
			queue = append(queue, p)
		}
	}
	var callers map[*ir.Name][]*ir.Name
	for _, fn := range funcs {
		ir.VisitList(fn.Body, func(n ir.Node) {
			switch n := n.(type) {
			case *ir.AssignListStmt:
				// Every slot in a rotation needs an interchangeable allocation.
				// planPointerStorage also recognizes these simultaneous stores.
				if pointerRotation(n) {
					for _, x := range n.Lhs {
						require(x)
					}
				}
			case *ir.IndexExpr:
				if n.Op() == ir.OINDEXMAP && identityMap(n.X.Type()) {
					if p, ok := n.Index.(*ir.Name); ok && (n.Assigned || p.Class == ir.PAUTO) {
						require(p)
					}
				}
			case *ir.CallExpr:
				if n.Op() == ir.ODELETE && len(n.Args) == 2 && identityMap(n.Args[0].Type()) {
					if p, ok := n.Args[1].(*ir.Name); ok && p.Class == ir.PAUTO {
						require(p)
					}
					return
				}
				target := directTarget(n)
				if target == nil || target.Type().Recv() != nil || target.Type().NumParams() != len(n.Args) {
					return
				}
				for i, arg := range n.Args {
					p, ok := arg.(*ir.Name)
					if !ok || !p.Type().IsPtr() || p.Class != ir.PPARAM && !candidates.Has(p) {
						continue
					}
					param := target.Type().Param(i)
					if !local[target] {
						if _, checked := pkg.OwnershipSummaries[target]; checked && escape.ParseLeaks(param.Note).Heap() == 0 {
							require(p)
						}
						continue
					}
					q, ok := param.Nname.(*ir.Name)
					if !ok || q == nil {
						continue
					}
					if callers == nil {
						callers = make(map[*ir.Name][]*ir.Name)
					}
					callers[q] = append(callers[q], p)
				}
			}
		})
	}
	for i := 0; i < len(queue); i++ {
		for _, p := range callers[queue[i]] {
			require(p)
		}
	}
	return need
}
