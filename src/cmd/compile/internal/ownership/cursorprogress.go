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

// Check a complete iteration in isolation. The loop test makes the
// suffix nonempty. On every edge to the post statement, including
// continue, the width must have been obtained in this iteration from
// that suffix. Its result contract makes the sum strictly larger and
// at most len(input), so the addition cannot wrap.
func boundedCursorLoop(fn *ir.Func, loop *ir.ForStmt) bool {
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.OLT || len(test.Init()) != 0 || loop.Post == nil || len(loop.Post.Init()) != 0 {
		return false
	}
	x, ok := test.X.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO || x.Addrtaken() || x.IsClosureVar() || x.Type() != types.Types[types.TINT] {
		return false
	}
	width := cursorStep(loop.Post, x)
	length, ok := test.Y.(*ir.UnaryExpr)
	if width == nil || !ok || length.Op() != ir.OLEN || len(length.Init()) != 0 {
		return false
	}
	p, ok := length.X.(*ir.Name)
	if !ok || p.Curfn != fn || p.Class != ir.PAUTO && p.Class != ir.PPARAM || p.Addrtaken() || p.IsClosureVar() || !(p.Type().IsString() || view(p.Type())) || writesIndices(loop.Body, x, p) {
		return false
	}
	post := new(flowPoint)
	targets := flowTargets{}.enter(loop.Label, new(flowPoint), post)
	r := new(valueFlow).region(fn, loop.Body, nil, post, targets)
	if r == nil || len(post.pred) == 0 {
		return false
	}
	goal := valueGoal{header: p, offset: x, nonnegative: true, progress: true}
	q := r.require(r.need(post, width, goal))
	r.solve()
	return !q.failed
}
