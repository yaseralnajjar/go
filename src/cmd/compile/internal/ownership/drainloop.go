// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A borrowed cursor or a local slice (including a lowered chain) can
// serve as the loop counter. The checker proves cuts are in bounds. Here
// we must also prove the header never grows and that no backedge can
// bypass every strict cut. A bounded suffix can consume zero bytes
// provided some other step on that path guarantees progress.
// Returning or breaking needs no progress.
func boundedTruncation(fn *ir.Func, loop *ir.ForStmt) bool {
	x, minimum, _ := lengthBounds(loop.Cond)
	if minimum <= 0 || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() || len(loop.Init()) != 0 ||
		anyWithHidden(loop.Cond, func(n ir.Node) bool { return len(n.Init()) != 0 }) {
		return false
	}
	if x.Class != ir.PPARAM && (x.Class != ir.PAUTO || !x.Type().IsSlice()) {
		return false
	}

	// Match all writes, including initializers and range targets, to
	// explicit steps in the graph. A hidden assignment is not a step.
	writes := 0
	if anyWithHidden(loop, func(n ir.Node) bool {
		if n.Op() == ir.OCLOSURE || n.Op() == ir.OGOTO {
			return true
		}
		if writesIndex(n, x, nil) {
			writes++
			_, ok := n.(*ir.AssignStmt)
			return !ok
		}
		return false
	}) || writes == 0 {
		return false
	}

	back := new(flowPoint)
	r := new(valueFlow).region(fn, nil, func(g *flowGraph) *flowPoint { return g.iteration(loop, back) })
	if r == nil || r.blocked[x] {
		return false
	}
	// For a suffix, boundedness alone prevents growth. Keep a
	// separate progress proof for each variable cut. Only steps with
	// a successful proof can discharge a path to the backedge.
	optional := make(map[*flowPoint]*valueProof)
	var required []*valueProof
	for p, n := range r.flow.stmt {
		as, ok := n.(*ir.AssignStmt)
		if !ok || as.X != x {
			continue
		}
		writes--
		step := advanceStep(as, x)
		if step == 0 {
			if x.Class != ir.PAUTO || !shortensSlice(fn, r.flow, p, as, x, minimum) {
				return false
			}
			continue
		}
		if step > minimum || !as.Y.(*ir.SliceExpr).Bounded() {
			return false
		}
		if step != variableAdvance {
			continue
		}
		width, goal := countOperand(as.Y)
		if width == nil {
			return false
		}
		// For s[i+1:] the strict bound 0 <= i < len(s) proves a
		// positive, non-wrapping step. For s[i:] require either a
		// direct guard or a decoder that advances on nonempty input.
		// Later calls may return zero after reaching the end.
		v := as.Y.(*ir.SliceExpr)
		suffix := suffixWindow(v, x) && v.Low == width
		if !goal.strict {
			if r.positiveStep(p, width, suffix) {
				continue
			}
			goal.progress = true
		}
		if len(optional)+len(required) == 0 {
			r.indexCountWrites()
		}
		proof := r.require(r.need(p, width, goal))
		if suffix {
			optional[p] = proof
		} else {
			required = append(required, proof)
		}
	}
	r.solve()
	return writes == 0 && allProven(required) && r.flow.mustAdvance(r.entry, back, x, optional)
}

// A successful bounds proof permits an empty step. A direct guard
// must exclude zero on every path inside this iteration.
func (r *reachingValues) positiveStep(p *flowPoint, n *ir.Name, boundedSuffix bool) bool {
	if n.Curfn != r.fn || n.Class != ir.PAUTO && n.Class != ir.PPARAM || n.Addrtaken() || n.IsClosureVar() || r.blocked[n] {
		return false
	}
	return r.flow.checkGuard(r.entry, p, n, false, func(test *ir.BinaryExpr, yes bool) bool {
		if boundedSuffix {
			// The bounds check already proves n >= 0. Excluding
			// zero on this edge is sufficient, even for n != 0.
			zero, known := testZero(test, n)
			return known && zero != yes
		}
		return countLowerBound(test, yes, n, 1)
	})
}

// Trace backwards until a guaranteed advance on every path to the
// next iteration. The caller has proved that all writes are monotone.
// A nil proof means progress was established directly.
func (f *forwardFlow) mustAdvance(entry, back *flowPoint, x *ir.Name, optional map[*flowPoint]*valueProof) bool {
	seen := make(map[*flowPoint]bool)
	work := []*flowPoint{back}
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		if proof := optional[p]; (proof == nil || !proof.failed) && writesIndex(f.stmt[p], x, nil) {
			continue
		}
		if p == entry {
			return false
		}
		work = append(work, p.pred...)
	}
	return true
}

func shortensSlice(fn *ir.Func, f *forwardFlow, p *flowPoint, as *ir.AssignStmt, x *ir.Name, minimum int64) bool {
	v, ok := as.Y.(*ir.SliceExpr)
	if !ok || as.Def || len(as.Init()) != 0 || v.Op() != ir.OSLICE || !v.Bounded() || v.X != x || len(v.Init()) != 0 ||
		v.Low != nil && !integerLiteral(v.Low, 0) || v.Max != nil {
		return false
	}
	high := v.High
	if pointerSlice(x.Type()) {
		// The drop and reslice must use the very same saved endpoint.
		if len(p.pred) != 1 || borrowRuntimeCall(f.stmt[p.pred[0]]) != "ownershipDropPointers" {
			return false
		}
		high = pointerCut(fn, f, p.pred[0], as)
	}
	return high != nil && len(high.Init()) == 0 && (integerLiteral(high, 0) || fromEnd(high, x, minimum))
}
