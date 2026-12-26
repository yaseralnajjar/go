// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
)

// Search backwards from every release of a short-lived owner. Stop at
// a definite removal or the start of this generation. A path reaching
// a possible insertion first can leave a stale identity in the table.
//
// A checked insertion must name both the exact table and the owner in
// one operation, including after ordering and at deferred call replay.
// A read-only lookup cannot introduce the key. Treat every other joint
// use conservatively, including an unknown call.
// The lifetime audit has already checked both definitions and drops.
func keyRemoved(g *flowGraph, m, p *ir.Name) bool {
	var work []*flowPoint
	for _, use := range g.uses[p] {
		if staticFree(g.forward.stmt[use], p, p.Type().Elem().Size()) {
			work = append(work, use.pred...)
		}
	}
	seen := make(map[*flowPoint]bool)
	for len(work) != 0 {
		point := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[point] || point.def == p || point.def == m {
			continue
		}
		seen[point] = true
		if removesKey(g.forward.stmt[point], m, p) {
			continue
		}
		if point.accessesTable(m) {
			for _, access := range point.uses {
				if access.root == p {
					return false
				}
			}
		}
		work = append(work, point.pred...)
	}
	return true
}

// A conditional expression or a call that might clear the table cannot
// prove removal. Accept only the standalone builtins. Ordering converts
// the key to an unsafe pointer without changing its source.
func removesKey(stmt ir.Node, m, p *ir.Name) bool {
	if stmt == nil || len(stmt.Init()) != 0 {
		return false
	}
	switch n := stmt.(type) {
	case *ir.UnaryExpr:
		return n.Op() == ir.OCLEAR && n.X == m
	case *ir.CallExpr:
		if n.Op() != ir.ODELETE || len(n.Args) != 2 || n.Args[0] != m || n.Fun != nil || n.GoDefer || n.IsDDD || n.Reshape || n.DeferAt != nil || len(n.KeepAlive) != 0 {
			return false
		}
		if n.RType != nil && !staticAddr(n.RType, reflectdata.TypeLinksym(m.Type())) {
			return false
		}
		key := n.Args[1]
		return key == p || ValidPointerMapKey(m.Curfn, m, key) && key.(*ir.ConvExpr).X == p
	}
	return false
}
