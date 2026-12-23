// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
)

// A parser can select a nonzero radix either by checking the argument
// or by overwriting it. A lexical bound alone cannot cover their join.
// Follow every path along which the entry value could still be zero.
// Reject the proof if any write could reintroduce zero, including an
// indirect store or an implicit assignment at the loop backedge.
func (reads presenceReads) verifyDivisors(fn *ir.Func) {
	g, entry := reads.graph(fn)
	if !g.valid {
		return
	}
	f := g.forward
	uses := make(map[*ir.Name][]*ir.BinaryExpr)
	for _, r := range reads {
		op := r.site.(*ir.BinaryExpr)
		x := r.name
		if (op.Op() == ir.ODIV || op.Op() == ir.OMOD) && divisorSource(op.Y) == x &&
			len(f.presence.sites[op]) == 1 && !x.Addrtaken() && !x.IsClosureVar() {
			uses[x] = append(uses[x], op)
		}
	}
	for x, ops := range uses {
		zero := f.zeroPaths(fn, entry, x)
		if zero == nil {
			continue
		}
		for _, op := range ops {
			if !zero[f.presence.sites[op][0]] {
				op.SetBounded(true)
			}
		}
	}
}

func (f *forwardFlow) zeroPaths(fn *ir.Func, entry *flowPoint, x *ir.Name) map[*flowPoint]bool {
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		if cl, ok := n.(*ir.ClosureExpr); ok && capturesLocal(cl.Func, x) {
			return true
		}
		if writesIndex(n, x, nil) {
			as, ok := n.(*ir.AssignStmt)
			if !ok || as.Y == nil || !ir.IsConst(as.Y, constant.Int) || constant.Sign(as.Y.Val()) == 0 {
				return true
			}
		}
		return ir.DoChildrenWithHidden(n, invalid)
	}
	if ir.DoChildrenWithHidden(fn, invalid) {
		return nil
	}
	zero := map[*flowPoint]bool{entry: true}
	work := []*flowPoint{entry}
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if as, ok := f.stmt[p].(*ir.AssignStmt); ok && as.X == x {
			continue
		}
		next := f.next[p]
		if cmp, ok := f.predicate[p].(*ir.BinaryExpr); ok && len(next) == 2 {
			if yes, known := testZero(cmp, x); known {
				if yes {
					next = next[:1]
				} else {
					next = next[1:]
				}
			}
		}
		for _, q := range next {
			if !zero[q] {
				zero[q] = true
				work = append(work, q)
			}
		}
	}
	return zero
}

// Evaluate only a direct comparison with an integer literal. Converting
// a nonzero operand to a narrower type can produce a zero divisor.
func testZero(cmp *ir.BinaryExpr, x *ir.Name) (bool, bool) {
	a, b, op := cmp.X, cmp.Y, cmp.Op()
	if b == x {
		a, b, op = b, a, commuteComparison(op)
	}
	if a != x || len(cmp.Init()) != 0 || !ir.IsConst(b, constant.Int) || len(b.Init()) != 0 {
		return false, false
	}
	sign := constant.Sign(b.Val())
	switch op {
	case ir.OEQ:
		return sign == 0, true
	case ir.ONE:
		return sign != 0, true
	case ir.OLT:
		return sign > 0, true
	case ir.OLE:
		return sign >= 0, true
	case ir.OGT:
		return sign < 0, true
	case ir.OGE:
		return sign <= 0, true
	}
	return false, false
}
