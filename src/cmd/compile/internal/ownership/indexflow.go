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

func (f *valueFlow) proveIndices(r *reachingValues) {
	need, require := r.need, r.require
	access := func(at *ir.IndexExpr, p *flowPoint) valueNeed {
		length := at.X.Type().NumElem()
		return need(p, indexOperand(at.Index, length), valueGoal{length: length})
	}
	for at, p := range f.points {
		if p != nil {
			require(access(at, p))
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
	for at, p := range f.points {
		if p != nil && !r.proofs[access(at, p)].failed {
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

func (g valueGoal) indexSource(n ir.Node, x *ir.Name) (*ir.Name, bool) {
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
