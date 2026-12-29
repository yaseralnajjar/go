// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A decoder may return zero on empty input. Retain exactly the edges
// that could be taken with a nonempty input, including any edge whose
// predicate we do not understand. Use the original length even if
// the function subsequently consumes its copy of the header.
func (r *reachingValues) nonemptyPaths(b *lengthLimitProof) map[*flowPoint]bool {
	seen := map[*flowPoint]bool{r.entry: true}
	queue := []*flowPoint{r.entry}
	for i := 0; i < len(queue); i++ {
		p := queue[i]
		next := r.flow.next[p]
		if test, ok := r.flow.predicate[p].(*ir.BinaryExpr); ok && len(next) == 2 && next[0] != next[1] {
			v, op, k := limitOperands(test)
			if k >= 0 && (b.snapshot != nil && v == b.snapshot || b.stable && currentLength(v, b.input)) {
				switch {
				case k == 0 && (op == ir.OEQ || op == ir.OLE), k == 1 && op == ir.OLT:
					next = next[1:]
				case k == 0 && (op == ir.ONE || op == ir.OGT), k == 1 && op == ir.OGE:
					next = next[:1]
				}
			}
		}
		for _, child := range next {
			if !seen[child] {
				seen[child] = true
				queue = append(queue, child)
			}
		}
	}
	return seen
}

// Every path back to the condition must advance the cursor using
// widths derived from the current suffix. The first advance has a
// nonempty suffix, so is strictly positive. Later steps may consume
// zero at the end, but cannot wrap or move backwards.
func boundedCursorLoop(fn *ir.Func, loop *ir.ForStmt) bool {
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.OLT || len(test.Init()) != 0 {
		return false
	}
	x, ok := test.X.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO || x.Addrtaken() || x.IsClosureVar() || x.Type() != types.Types[types.TINT] {
		return false
	}
	length, ok := test.Y.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN || len(length.Init()) != 0 {
		return false
	}
	p, ok := length.X.(*ir.Name)
	if !ok || p.Curfn != fn || p.Class != ir.PAUTO && p.Class != ir.PPARAM || p.Addrtaken() || p.IsClosureVar() || !(p.Type().IsString() || view(p.Type())) {
		return false
	}

	// Require a distinct statement in the graph for every write,
	// including writes inside initializers and nested loops.
	writes := 0
	invalid := func(n ir.Node) bool {
		if n.Op() == ir.OCLOSURE || n.Op() == ir.OGOTO || writesIndex(n, p, nil) {
			return true
		}
		if writesIndex(n, x, nil) {
			writes++
			return len(n.Init()) != 0 || cursorStep(n, x) == nil
		}
		return false
	}
	if ir.Any(loop.Post, invalid) {
		return false
	}
	for _, stmt := range loop.Body {
		if ir.Any(stmt, invalid) {
			return false
		}
	}
	if writes == 0 {
		return false
	}

	back := new(flowPoint)
	r := new(valueFlow).region(fn, nil, func(g *flowGraph) *flowPoint { return g.iteration(loop, back) })
	if r == nil || r.blocked[x] || r.blocked[p] || !r.flow.mustAdvance(r.entry, back, x, nil) {
		return false
	}
	goal := valueGoal{header: p, offset: x, nonnegative: true, progress: true}
	var steps []*valueProof
	for at, stmt := range r.flow.stmt {
		if width := cursorStep(stmt, x); width != nil {
			steps = append(steps, r.require(r.need(at, width, goal)))
		}
	}
	if len(steps) != writes {
		return false
	}
	r.solve()
	for _, proof := range steps {
		if proof.failed {
			return false
		}
	}
	return true
}
