// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A borrowed head denotes the same node until a push, pop or reset.
// A payload write changes the node itself and is visible through both
// names. Rewrite only the copies whose last use precedes every change
// of head. The chain checker still checks each access and rejects any
// escape of a node address.
func foldChainAliases(fn *ir.Func, roots map[*ir.Name]*chain) {
	var oracle ir.ReassignOracle
	var aliases map[*ir.Name]*ir.Name
	var order []*ir.Name
	cursors := make(map[*ir.Name]bool)
	ir.Visit(fn, func(n ir.Node) {
		if loop, ok := n.(*ir.ForStmt); ok {
			if cursor := borrowCursor(loop, roots, aliases); cursor != nil {
				cursors[cursor] = true
			}
			return
		}
		as, ok := n.(*ir.AssignStmt)
		if !ok || !as.Def {
			return
		}
		src, ok := as.Y.(*ir.Name)
		if !ok {
			return
		}
		head := aliases[src]
		if roots[src] != nil || cursors[src] {
			head = src
		}
		if head == nil {
			return
		}
		x := recordLocal(fn, as)
		if x == nil || x.Defn != as || !recordDecl(as, x) || x.DictIndex != head.DictIndex || !types.IdenticalStrict(x.Type(), head.Type()) {
			return
		}
		if aliases == nil {
			oracle.Init(fn)
			aliases = make(map[*ir.Name]*ir.Name)
		}
		if !oracle.Reassigned(x) {
			aliases[x] = head
			order = append(order, x)
		}
	})
	if len(order) == 0 {
		return
	}

	g := newForwardGraph()
	for _, x := range order {
		g.uses[x] = nil
	}
	g.list(fn.Body, nil, flowTargets{})
	if !g.valid {
		return
	}

	// The only writes accepted by lowerChains are simple assignments.
	// Account for every such write, including assignments in initializers.
	// Each declared copy occurs on the left and in its declaration.
	// All remaining uses must also be present in the flow graph.
	uses := make(map[*ir.Name]int)
	writes := make(map[*ir.AssignStmt]bool)
	for _, stmt := range g.forward.stmt {
		if as, ok := stmt.(*ir.AssignStmt); ok {
			writes[as] = true
		}
	}
	ir.Visit(fn, func(n ir.Node) {
		switch n := n.(type) {
		case *ir.Name:
			if aliases[n] != nil {
				uses[n]++
			}
		case *ir.AssignStmt:
			if x, ok := n.X.(*ir.Name); ok && (roots[x] != nil || cursors[x]) && !writes[n] {
				g.valid = false
			}
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				delete(aliases, v.Canonical())
			}
		}
	})
	if !g.valid {
		return
	}

	// Process reborrows in declaration order. If q := p cannot be
	// traced through a valid p := head, q must not be redirected to
	// the current head even if no further writes follow q's definition.
	for _, x := range order {
		head := aliases[x]
		src := x.Defn.(*ir.AssignStmt).Y.(*ir.Name)
		if head == nil || src != head && aliases[src] != head {
			delete(aliases, x)
			continue
		}
		remaining := uses[x] - 2
		for _, point := range g.uses[x] {
			for _, access := range point.uses {
				if access.root == x {
					remaining--
				}
			}
		}
		bound := false
		g.liveOut(x, func(p *flowPoint) {
			if p.def == x {
				bound = true
			}
			if as, ok := g.forward.stmt[p].(*ir.AssignStmt); ok && as.X == head {
				delete(aliases, x)
			}
		})
		if !bound || remaining != 0 {
			delete(aliases, x)
		}
	}
	if len(aliases) != 0 {
		substituteAliases(fn, aliases)
	}
}

// A traversal cursor has its own lifetime. A copy can be used within
// an iteration if the loop post cannot change the cursor before a read.
func borrowCursor(loop *ir.ForStmt, roots map[*ir.Name]*chain, aliases map[*ir.Name]*ir.Name) *ir.Name {
	if len(loop.Init()) != 1 {
		return nil
	}
	init, ok := loop.Init()[0].(*ir.AssignStmt)
	if !ok {
		return nil
	}
	src, _ := init.Y.(*ir.Name)
	if head := aliases[src]; head != nil {
		src = head
	}
	if c := roots[src]; c != nil {
		return c.cursor(loop, init)
	}
	return nil
}
