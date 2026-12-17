// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// An array index reads its value before the surrounding assignment
// commits. Prove a bound at that point, without changing the expression
// or using the value to distinguish two possibly overlapping borrows.
type indexFlow struct {
	points  map[*ir.IndexExpr]*flowPoint
	blocked map[*ir.Name]bool
}

func (f *indexFlow) record(n ir.Node, p *flowPoint, stmt ir.Node) {
	switch v := n.(type) {
	case *ir.IndexExpr:
		if prev, ok := f.points[v]; ok {
			if prev != nil {
				// A shared node must have a proof for every occurrence.
				delete(f.points, v)
			} else {
				f.points[v] = p
			}
		}
	case *ir.ClosureExpr:
		for _, x := range v.Func.ClosureVars {
			f.blocked[x.Canonical()] = true
		}
	case *ir.AssignStmt, *ir.AssignListStmt, *ir.AssignOpStmt:
		if n != stmt {
			// A receive in a select clause, for example, writes on just one
			// outgoing edge. It has no independent assignment point here.
			f.blockWrites(n)
		}
	}
}

func (f *indexFlow) blockWrites(n ir.Node) {
	block := func(x ir.Node) {
		if name, ok := x.(*ir.Name); ok {
			f.blocked[name] = true
		}
	}
	switch v := n.(type) {
	case *ir.AssignStmt:
		block(v.X)
	case *ir.AssignListStmt:
		for _, x := range v.Lhs {
			block(x)
		}
	case *ir.AssignOpStmt:
		block(v.X)
	case *ir.RangeStmt:
		block(v.Key)
		block(v.Value)
	}
}

func boundLocalIndices(fn *ir.Func, points map[*ir.IndexExpr]*flowPoint) {
	g := newForwardGraph()
	f := g.forward
	indices := &indexFlow{points: points, blocked: make(map[*ir.Name]bool)}
	f.indices = indices
	entry := g.list(fn.Body, nil, flowTargets{})
	if !g.valid || entry == nil {
		return
	}
	// A range may execute zero times. Its implicit writes cannot
	// establish a bound on the exit edge.
	for _, n := range f.stmt {
		if _, ok := n.(*ir.RangeStmt); ok {
			indices.blockWrites(n)
		}
	}
	// An initializer inside an operand may run after an earlier operand
	// has read the same local. Do not assume it runs before every read.
	for _, lists := range f.initializers {
		for _, init := range lists {
			ir.VisitList(init.body, indices.blockWrites)
		}
	}
	indices.prove(fn, f, entry)
}

// A requirement asks whether x is in [0, length) on entry to a point.
// All accesses to arrays of the same length can share this proof.
type indexNeed struct {
	before *flowPoint
	x      *ir.Name
	length int64
}

type indexProof struct {
	users  []*indexProof
	failed bool
}

// Walk backwards only as far as the reaching assignments. A copy needs
// the incoming value of its source. A loop can carry a requirement
// around a cycle, but every path into it must establish the bound.
// Propagate failures to all dependent uses before marking any access.
func (f *indexFlow) prove(fn *ir.Func, flow *forwardFlow, entry *flowPoint) {
	proofs := make(map[indexNeed]*indexProof)
	var work []indexNeed
	require := func(q indexNeed) *indexProof {
		if proof := proofs[q]; proof != nil {
			return proof
		}
		proof := new(indexProof)
		proofs[q] = proof
		work = append(work, q)
		return proof
	}
	for at, p := range f.points {
		if p != nil {
			require(indexNeed{p, at.Index.(*ir.Name), at.X.Type().NumElem()})
		}
	}
	var failed []*indexProof
	fail := func(proof *indexProof) {
		if !proof.failed {
			proof.failed = true
			failed = append(failed, proof)
		}
	}
	for len(work) > 0 {
		q := work[len(work)-1]
		work = work[:len(work)-1]
		proof := proofs[q]
		p, x := q.before, q.x
		if p == entry || len(p.pred) == 0 || x.Curfn != fn || x.Class != ir.PAUTO ||
			x.IsClosureVar() || x.Addrtaken() || x.AutoTemp() || f.blocked[x] {
			fail(proof)
			continue
		}
		for _, prev := range p.pred {
			source, ok := indexSource(flow.stmt[prev], x, q.length)
			if !ok {
				fail(proof)
				break
			}
			if source != nil {
				parent := require(indexNeed{prev, source, q.length})
				parent.users = append(parent.users, proof)
			}
		}
	}
	for len(failed) != 0 {
		proof := failed[len(failed)-1]
		failed = failed[:len(failed)-1]
		for _, user := range proof.users {
			fail(user)
		}
	}
	for at, p := range f.points {
		if p != nil && !proofs[indexNeed{p, at.Index.(*ir.Name), at.X.Type().NumElem()}].failed {
			at.SetBounded(true)
		}
	}
}

// Return the name whose incoming bound suffices for x after n.
// A nil name with ok means the assignment establishes the bound itself.
func indexSource(n ir.Node, x *ir.Name, length int64) (*ir.Name, bool) {
	if !writesIndex(n, x, nil) {
		return x, true
	}
	rhs := indexAssignment(n, x)
	if rhs == nil || len(rhs.Init()) != 0 || !types.Identical(rhs.Type(), x.Type()) {
		return nil, false
	}
	if indexFits(rhs, length) {
		return nil, true
	}
	// Reflecting an in-bounds value about the last index preserves
	// the interval, and subtraction cannot underflow.
	if sub, ok := rhs.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && bound(sub.X, -1) == length-1 {
		rhs = sub.Y
	}
	source, ok := rhs.(*ir.Name)
	return source, ok && types.Identical(source.Type(), x.Type())
}

func indexAssignment(n ir.Node, x *ir.Name) ir.Node {
	switch a := n.(type) {
	case *ir.AssignStmt:
		return a.Y
	case *ir.AssignListStmt:
		if a.Op() == ir.OAS2 && len(a.Lhs) == len(a.Rhs) {
			// The last assignment wins. All RHS values are evaluated before
			// any store, so a swap must use the incoming values.
			for i := len(a.Lhs) - 1; i >= 0; i-- {
				if a.Lhs[i] == x {
					return a.Rhs[i]
				}
			}
		}
	}
	return nil
}
