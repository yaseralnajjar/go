// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Use a single iteration space for launch accounting, capture slots,
// joins and cancellation. In a three-clause loop the condition is
// evaluated on every trip and the post statement runs on the next
// iteration's copy of the variable. Both distinctions must be inert
// before changing the loop to an integer range.
func normalizeLaunchLoops(fn *ir.Func) {
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(body *ir.Nodes) {
			for i, stmt := range *body {
				loop, ok := stmt.(*ir.ForStmt)
				if !ok {
					continue
				}
				if ir.Any(loop, func(n ir.Node) bool {
					if n.Op() == ir.OGO {
						return true
					}
					_, method := waitCall(n)
					return method == ".Go"
				}) {
					if r := launchRange(fn, loop); r != nil {
						(*body)[i] = r
					}
				}
			}
		})
	})
}

func launchRange(fn *ir.Func, loop *ir.ForStmt) *ir.RangeStmt {
	key, limit := iterationSpace(fn, loop)
	if key == nil {
		return nil
	}
	r := ir.NewRangeStmt(loop.Pos(), key, nil, limit, loop.Body, true)
	r.SetInit(loop.Init()[0].Init())
	r.Def = true
	r.SetTypecheck(loop.Typecheck())
	key.Defn = r
	return r
}

// iterationSpace proves that the counter enumerates [0, limit) without
// repeats. Callers that only need an ordinal need not rewrite the loop.
func iterationSpace(fn *ir.Func, loop *ir.ForStmt) (*ir.Name, ir.Node) {
	if loop.Label != nil || !loop.DistinctVars || len(loop.Init()) != 1 {
		return nil, nil
	}
	init, ok := loop.Init()[0].(*ir.AssignStmt)
	if !ok || !init.Def || len(init.Init()) != 1 || bound(init.Y, -1) != 0 || len(init.Y.Init()) != 0 {
		return nil, nil
	}
	key, op, step := counterStep(fn, loop)
	if key == nil || key != init.X || key.Class != ir.PAUTO || key.Defn != init || key.AutoTemp() || op != ir.OADD || bound(step, -1) != 1 {
		return nil, nil
	}
	decl, ok := init.Init()[0].(*ir.Decl)
	if !ok || decl.X != key {
		return nil, nil
	}
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok {
		return nil, nil
	}
	cmp, limit := counterBound(test, true, key)
	if cmp != ir.OLT {
		return nil, nil
	}
	if x, ok := limit.(*ir.Name); ok {
		if x.Curfn != fn || !stableWorkerLocal(x) {
			return nil, nil
		}
	} else if bound(limit, -1) < 0 {
		return nil, nil
	}
	if writesCounter(loop.Body, key) {
		return nil, nil
	}
	return key, limit
}

// A captured counter is read through a different name inside each
// closure. Reject writes through any of those names, even in nested
// callbacks. Address-taking also allows an indirect write.
func writesCounter(body ir.Nodes, key *ir.Name) bool {
	if key.Addrtaken() {
		return true
	}
	for _, stmt := range body {
		if ir.Any(stmt, func(n ir.Node) bool {
			if lit, ok := n.(*ir.ClosureExpr); ok {
				for _, v := range lit.Func.ClosureVars {
					if v.Outer == key && writesCounter(lit.Func.Body, v) {
						return true
					}
				}
			}
			return writesIndex(n, key, nil)
		}) {
			return true
		}
	}
	return false
}
