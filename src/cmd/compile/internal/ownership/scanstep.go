// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// scanOffset recognizes i+d for a nonnegative constant d. A bound
// on the mathematical sum must be established before using the index.
func scanOffset(n ir.Node, i *ir.Name) int64 {
	if n == i {
		return 0
	}
	add, ok := n.(*ir.BinaryExpr)
	if !ok || add.Op() != ir.OADD || len(add.Init()) != 0 || add.X != i || len(add.Y.Init()) != 0 {
		return -1
	}
	return bound(add.Y, -1)
}

// Given 0 <= i < len(s), determine how many additional elements a
// branch guarantees. The subtraction cannot underflow an int. Only
// i+1 is known not to wrap without a stronger incoming fact.
func scanAhead(test *ir.BinaryExpr, yes bool, i, s *ir.Name) int64 {
	if test == nil || len(test.Init()) != 0 || !(yes && test.Op() == ir.OLT || !yes && test.Op() == ir.OGE) {
		return 0
	}
	if currentLength(test.Y, s) && scanOffset(test.X, i) == 1 {
		return 1
	}
	if sub, ok := test.Y.(*ir.BinaryExpr); ok && test.X == i && sub.Op() == ir.OSUB && len(sub.Init()) == 0 && currentLength(sub.X, s) && len(sub.Y.Init()) == 0 {
		return max(0, bound(sub.Y, -1))
	}
	return 0
}

// steppedScan checks a forward loop with extra advances inside its
// body. At entry the loop test proves that the current element exists.
// Every additional step must preserve that invariant, so the final
// unit post remains safe, including on continue and at MaxInt.
func steppedScan(fn *ir.Func, loop *ir.ForStmt, s *ir.Name) bool {
	if s == nil || s.Curfn != fn || s.Addrtaken() || s.IsClosureVar() || writesIndices(loop.Body, s, nil) {
		return false
	}
	i, start := forwardScan(fn, loop, s)
	if i == nil || bound(start, -1) < 0 {
		return false
	}
	events := make(map[ir.Node]*flowPoint)
	for _, stmt := range loop.Body {
		if ir.Any(stmt, func(n ir.Node) bool {
			if writesIndex(n, i, nil) {
				step, ok := n.(*ir.AssignOpStmt)
				if !ok || step.AsOp != ir.OADD || len(step.Init()) != 0 || len(step.Y.Init()) != 0 || bound(step.Y, 0) <= 0 {
					return true
				}
				events[n] = nil
			}
			if at, ok := n.(*ir.IndexExpr); ok && at.X == s && scanOffset(at.Index, i) > 0 {
				events[at] = nil
			}
			return false
		}) {
			return false
		}
	}
	g := newForwardGraph()
	g.forward.events = events
	exit := new(flowPoint)
	entry := g.list(loop.Body, exit, flowTargets{}.enter(loop.Label, exit, exit))
	if !g.valid {
		return false
	}
	for n, p := range events {
		if p == nil || n.Op() == ir.OASOP && g.forward.stmt[p] != n {
			return false
		}
	}

	// At joins keep the least lookahead on any incoming path. Forget
	// all extra space after a step so even a nested cycle cannot spend
	// the same proof twice.
	ahead := map[*flowPoint]int64{entry: 0}
	work := []*flowPoint{entry}
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		have := ahead[p]
		if step, ok := g.forward.stmt[p].(*ir.AssignOpStmt); ok && step.X == i {
			if bound(step.Y, 0) > have {
				return false
			}
			have = 0
		}
		next := g.forward.next[p]
		for arm, q := range next {
			n := have
			if len(next) == 2 && next[0] != next[1] {
				test, _ := g.forward.predicate[p].(*ir.BinaryExpr)
				n = max(n, scanAhead(test, arm == 0, i, s))
			}
			if old, seen := ahead[q]; !seen || n < old {
				ahead[q] = n
				work = append(work, q)
			}
		}
	}
	for node, p := range events {
		if at, ok := node.(*ir.IndexExpr); ok && scanOffset(at.Index, i) <= ahead[p] {
			at.SetBounded(true)
		}
	}
	return true
}
