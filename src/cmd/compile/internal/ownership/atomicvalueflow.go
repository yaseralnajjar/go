// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A failed CAS with a nil expectation also establishes presence.
// It could fail only because another writer had published first.
func (a valueAccess) publishes() bool {
	return a.op == "Store" || a.op == "Swap" || a.op == "CompareAndSwap" && a.args[0] == nil
}

// A published value can change, but it can never become empty again.
// Follow the paths on which the initial empty state may still reach a
// read. This is a may-analysis: a single predecessor is enough to
// keep an assertion unsafe, including at joins and loop backedges.
// A worker inherits only facts proved at its actual launch.
func (p *valuePlan) provePresence(fn *ir.Func, root *ir.GoDeferStmt) {
	sites := make(map[ir.Node]*flowPoint)
	cells := make(map[*valueCell]bool)
	ir.Visit(fn, func(n ir.Node) {
		switch n := n.(type) {
		case *ir.CallExpr:
			if a, ok := p.calls[n]; ok {
				sites[n] = nil
				cells[a.cell] = true
			}
		case *ir.TypeAssertExpr:
			if x, ok := n.X.(*ir.Name); ok && p.saved[x] != nil {
				sites[n] = nil
			}
		case *ir.GoDeferStmt:
			if n.Op() == ir.OGO {
				sites[n] = nil
			}
		}
	})
	if len(sites) == 0 {
		return
	}
	r := new(valueFlow).graph(fn, sites)
	if r == nil {
		return
	}
	for cell := range cells {
		empty := make(map[*flowPoint]bool)
		if root == nil || !cell.present[root] {
			work := []*flowPoint{r.entry}
			for len(work) > 0 {
				at := work[len(work)-1]
				work = work[:len(work)-1]
				if empty[at] {
					continue
				}
				empty[at] = true
				// Evaluate all arguments in the incoming state. The publication
				// holds only on a normal continuation of this entire statement.
				call, _ := r.flow.stmt[at].(*ir.CallExpr)
				if a := p.calls[call]; a.cell == cell && a.publishes() {
					continue
				}
				edges := r.flow.next[at]
				if test, ok := r.flow.predicate[at].(*ir.BinaryExpr); ok && len(edges) == 2 {
					if load, c := p.read(nilOperand(test)); c == cell {
						if p.calls[load].op == "Swap" {
							continue
						}
						if test.Op() == ir.OEQ {
							edges = edges[:1]
						} else {
							edges = edges[1:]
						}
					}
				}
				work = append(work, edges...)
			}
		}
		for n, at := range sites {
			switch n := n.(type) {
			case *ir.CallExpr:
				if p.calls[n].cell != cell {
					continue
				}
			case *ir.GoDeferStmt:
			default:
				continue
			}
			if at != nil && !empty[at] {
				cell.present[n] = true
			}
		}
	}
	for n, at := range sites {
		test, ok := n.(*ir.TypeAssertExpr)
		if !ok || at == nil {
			continue
		}
		x := test.X.(*ir.Name)
		cell := p.saved[x]
		guarded := func(test *ir.BinaryExpr, yes bool) bool {
			return nilOperand(test) == x && (test.Op() == ir.ONE) == yes
		}
		stored := func(stmt ir.Node) bool {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || as.X != x {
				return false
			}
			call, c := p.read(as.Y)
			return c == cell && c.present[call]
		}
		if r.flow.guardSince(r.entry, at, x, false, guarded, stored) {
			cell.present[test] = true
		}
	}
}
