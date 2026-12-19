// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A table borrow is immutable. A zero-initialized owner qualifies only
// after nullableSlots excludes transfers, aliases and captures. Either
// way a successful nil test is valid until the next store to the name.
type presenceRead struct {
	site ir.Node
	name *ir.Name
}
type presenceReads []presenceRead

type presenceFlow struct {
	sites  map[ir.Node][]*flowPoint
	nested map[*flowPoint][]*ir.LogicalExpr
}

func (a *presenceFlow) record(n ir.Node, p *flowPoint) bool {
	if _, tracked := a.sites[n]; tracked {
		a.sites[n] = append(a.sites[n], p)
	}
	// condition already splits top-level tests. Delay a nested
	// expression until evaluation so the operand walk is not reentered.
	if cond, ok := n.(*ir.LogicalExpr); ok && len(cond.Init()) == 0 {
		if a.nested == nil {
			a.nested = make(map[*flowPoint][]*ir.LogicalExpr)
		}
		a.nested[p] = append(a.nested[p], cond)
		return true
	}
	return false
}

// Check every occurrence of a field, including hidden operands, before
// rewriting and again on the body handed to walk. For a local slot the
// statement checker can also establish presence from a fresh allocation
// or lower a recoverable nil fault. Only grant it a proof for a unique
// dereference, which is consumed at that exact site.
func (reads presenceReads) verify(fn *ir.Func, c *checker) {
	if len(reads) == 0 {
		return
	}
	g := newForwardGraph()
	a := &presenceFlow{sites: make(map[ir.Node][]*flowPoint, len(reads))}
	for _, r := range reads {
		a.sites[r.site] = nil
	}
	g.forward.presence = a
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	for _, r := range reads {
		points := a.sites[r.site]
		if access, ok := r.site.(*ir.StarExpr); ok {
			if g.valid && len(points) == 1 && g.forward.provesPresent(entry, points[0], r.name) {
				c.recordDerefs(expressionFaults{access})
			}
			continue
		}
		if !g.valid || len(points) == 0 || !g.forward.provesPresent(entry, points[0], r.name) {
			reject(r.site, "lookup may return nil; check the result before reading its fields")
			return
		}
		a.sites[r.site] = points[1:]
	}
}

// Walk backwards from the read. Every path to the definition or
// function entry must cross a non-nil edge for this exact binding.
// Reaching the definition again in a loop invalidates the old fact.
func (f *forwardFlow) provesPresent(entry, read *flowPoint, x *ir.Name) bool {
	// Cache only completed proofs. A failed query for a local
	// slot must not establish presence for a subsequent query.
	seen := make(map[*flowPoint]bool)
	work := []*flowPoint{read}
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if p.seen == x || seen[p] {
			continue
		}
		seen[p] = true
		if p == entry || p.def == x {
			return false
		}
		if as, ok := f.stmt[p].(*ir.AssignStmt); ok && as.X == x {
			return false
		}
		for _, pred := range p.pred {
			if test, _ := f.predicate[pred].(*ir.BinaryExpr); test != nil && nilOperand(test) == x {
				next := f.next[pred]
				// Only the edge taken when x is non-nil proves presence.
				if len(next) == 2 && next[0] != next[1] &&
					(test.Op() == ir.ONE && next[0] == p || test.Op() == ir.OEQ && next[1] == p) {
					continue
				}
			}
			work = append(work, pred)
		}
	}
	for p := range seen {
		p.seen = x
	}
	return true
}
