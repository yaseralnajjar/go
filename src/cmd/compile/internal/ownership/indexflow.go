// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A literal at the declaration is a candidate, not a proof. Every
// reaching assignment must produce that value at the slice expression.
func endpointLiteral(n ir.Node) *ir.BasicLit {
	x, ok := n.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() || !x.Type().IsInteger() {
		return nil
	}
	lit, ok := assignmentValue(x.Defn, x).(*ir.BasicLit)
	if !ok || len(lit.Init()) != 0 || !types.Identical(lit.Type(), x.Type()) || bound(lit, -1) < 0 {
		return nil
	}
	return lit
}

func (r *reachingValues) indexNeed(index ir.Node, length int64, p *flowPoint) valueNeed {
	x := indexOperand(index, length)
	return r.need(p, x, valueGoal{length: length, nonnegative: !x.Type().IsUnsigned()})
}

func (f *valueFlow) proveIndices(r *reachingValues) {
	need, require := r.need, r.require
	for at, p := range f.points {
		if p != nil && indexOperand(at.Index, at.X.Type().NumElem()) != nil {
			require(r.indexNeed(at.Index, at.X.Type().NumElem(), p))
		}
	}
	type endpoint struct {
		slot  *ir.Node
		lit   *ir.BasicLit
		proof *valueProof
	}
	var endpoints []endpoint
	for at, p := range f.endpoints {
		if p == nil {
			continue
		}
		for _, slot := range []*ir.Node{&at.Low, &at.High, &at.Max} {
			if lit := endpointLiteral(*slot); lit != nil {
				q := need(p, (*slot).(*ir.Name), valueGoal{literal: lit})
				endpoints = append(endpoints, endpoint{slot, lit, require(q)})
			}
		}
	}
	r.solve()
	var uses map[*flowPoint][]indexUse
	for at, p := range f.points {
		if p == nil {
			continue
		}
		n := at.X.Type().NumElem()
		if indexOperand(at.Index, n) != nil && !r.proofs[r.indexNeed(at.Index, n, p)].failed {
			at.SetBounded(true)
		} else if stableOffset(at.Index) {
			if uses == nil {
				uses = make(map[*flowPoint][]indexUse)
			}
			uses[p] = append(uses[p], indexUse{at, at.Index})
		}
	}
	for site, b := range r.indexPaths(uses) {
		at := site.(*ir.IndexExpr)
		if b.hi < uint64(at.X.Type().NumElem()) {
			at.SetBounded(true)
		}
	}
	for _, e := range endpoints {
		if !e.proof.failed {
			x := *e.slot
			*e.slot = ir.NewBasicLit(x.Pos(), x.Type(), e.lit.Val())
		}
	}
}

// A comparison may establish either end of the half-open interval.
// Distinguish the actual CFG edge, including short-circuit fallthrough.
// Never add one to a limit that could already be the maximum integer.
func (f *forwardFlow) indexUpper(from, to *flowPoint, x *ir.Name, length int64, prefix *ir.Name) bool {
	test, ok := f.predicate[from].(*ir.BinaryExpr)
	next := f.next[from]
	if !ok || len(next) != 2 || next[0] == next[1] {
		return false
	}
	if prefix != nil {
		op := test.Op()
		switch {
		case test.X == x && test.Y == prefix:
		case test.Y == x && test.X == prefix:
			op = commuteComparison(op)
		default:
			return false
		}
		return next[0] == to && op == ir.OLT || next[1] == to && op == ir.OGE
	}
	v, op, k := limitOperands(test)
	if v != x || k < 0 {
		return false
	}
	if next[0] == to {
		return op == ir.OLT && k <= length || (op == ir.OLE || op == ir.OEQ) && k < length
	}
	return op == ir.OGE && k <= length || (op == ir.OGT || op == ir.ONE) && k < length
}

func (g *valueGoal) indexSource(n ir.Node, x *ir.Name) (*ir.Name, bool) {
	// If a later test already supplies the upper bound, an increment
	// preserves nonnegativity when its input is a valid index. Reprove
	// both endpoints before the increment, including on every backedge.
	if add, ok := n.(*ir.AssignOpStmt); ok && add.X == x && add.AsOp == ir.OADD && len(add.Init()) == 0 &&
		integerLiteral(add.Y, 1) && g.upper && g.nonnegative && g.length > 0 && uint64(g.length) <= indexTypeMax(x.Type()) {
		g.upper = false
		return x, true
	}
	if g.prefix != nil && !g.upper {
		// A proof against capacity cannot establish a bound against
		// the initialized prefix. Only follow an unchanged copy.
		y := copiedName(n, x)
		return y, y != nil
	}
	if r, ok := n.(*ir.RangeStmt); ok {
		// The graph puts this write on the edge into the body. It
		// establishes a bound only for a key, never for a value or a
		// channel receive. A later assignment supersedes this proof.
		if g.literal != nil || r.Key != x || r.Value == x {
			return nil, false
		}
		limit := indexIntervals(nil).rangeLimit(r)
		return nil, limit > 0 && limit <= g.length && uint64(limit-1) <= indexTypeMax(x.Type())
	}
	rhs := assignmentValue(n, x)
	if rhs == nil || len(rhs.Init()) != 0 || !types.Identical(rhs.Type(), x.Type()) {
		return nil, false
	}
	if g.literal != nil {
		if source, ok := rhs.(*ir.Name); ok {
			return source, true
		}
		return nil, bound(rhs, -1) == bound(g.literal, -1)
	}
	if indexFits(rhs, g.length) {
		return nil, true
	}
	source := indexOperand(rhs, g.length)
	if source != nil && rhs != source {
		// A reflection preserves the whole interval but swaps its
		// endpoints. Do not carry a one-sided fact across arithmetic.
		g.upper = false
		g.nonnegative = !source.Type().IsUnsigned()
	}
	return source, source != nil
}

// Both i and (length-1)-i are in bounds whenever i is. Subtraction
// stays within the same integer type and cannot underflow. This only
// proves a bound. The two expressions may select the same element.
func indexOperand(n ir.Node, length int64) *ir.Name {
	if x, ok := n.(*ir.Name); ok {
		return x
	}
	sub, ok := n.(*ir.BinaryExpr)
	if !ok || sub.Op() != ir.OSUB || length <= 0 || len(sub.Init()) != 0 ||
		len(sub.X.Init()) != 0 || bound(sub.X, -1) != length-1 {
		return nil
	}
	x, ok := sub.Y.(*ir.Name)
	if !ok || !x.Type().IsInteger() || !types.Identical(x.Type(), sub.Type()) {
		return nil
	}
	return x
}

// A published array has a separate, immutable length after the join.
// Require a strict upper bound against that length for every read,
// even if the index is a constant that fits the backing array.
func checkPrefixIndices(fn *ir.Func, length *ir.Name, reads []*ir.IndexExpr) {
	f := valueFlow{points: make(map[*ir.IndexExpr]*flowPoint)}
	for _, at := range reads {
		f.points[at] = nil
	}
	r := f.graph(fn, nil)
	proofs := make([]*valueProof, len(reads))
	if r != nil {
		for i, at := range reads {
			p := f.points[at]
			if p == nil {
				continue
			}
			size := at.X.Type().NumElem()
			if x, ok := at.Index.(*ir.Name); ok && x.Type() == length.Type() {
				proofs[i] = r.require(r.need(p, x, valueGoal{length: size, prefix: length, nonnegative: true}))
			} else if k := bound(at.Index, -1); k >= 0 && k < size {
				proofs[i] = r.require(r.need(p, length, valueGoal{sizeAtLeast: k + 1}))
			}
		}
		r.solve()
	}
	for i, proof := range proofs {
		if proof == nil || proof.failed {
			reject(reads[i], "cannot prove index within the published sequence length")
			return
		}
		reads[i].SetBounded(true)
	}
}
