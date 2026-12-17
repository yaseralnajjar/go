// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"sort"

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
	indexWrites(n, func(x *ir.Name) { f.blocked[x] = true })
}

func indexWrites(n ir.Node, visit func(*ir.Name)) {
	block := func(x ir.Node) {
		if name, ok := x.(*ir.Name); ok {
			visit(name)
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

// A straight-line block has only one way in. Between writes to x,
// all reads of x can ask the same question at the start of the
// block or just after the last write. This avoids a proof for
// every intervening statement for each distinct index.
type indexBlock struct {
	start  *flowPoint
	writes map[*ir.Name][]*flowPoint
}

type indexPosition struct {
	*indexBlock
	order int
}

type indexPositions map[*flowPoint]indexPosition

func (flow *forwardFlow) indexPositions(entry *flowPoint) indexPositions {
	at := make(indexPositions)
	block := func(p *flowPoint) {
		if at[p].indexBlock != nil {
			return
		}
		b := &indexBlock{start: p}
		for i := 0; ; i++ {
			at[p] = indexPosition{b, i}
			next := flow.next[p]
			if len(next) != 1 || len(next[0].pred) != 1 || next[0] == entry {
				return
			}
			indexWrites(flow.stmt[p], func(x *ir.Name) {
				if x.Type() == nil || !x.Type().IsInteger() {
					return
				}
				if b.writes == nil {
					b.writes = make(map[*ir.Name][]*flowPoint)
				}
				b.writes[x] = append(b.writes[x], next[0])
			})
			p = next[0]
		}
	}
	block(entry)
	for _, next := range flow.next {
		for _, p := range next {
			if len(next) > 1 || len(p.pred) > 1 {
				block(p)
			}
		}
	}
	return at
}

// Find the point immediately after the last write strictly before p.
// Questions at the write itself must see the old value.
func (at indexPositions) before(p *flowPoint, x *ir.Name) *flowPoint {
	loc, ok := at[p]
	if !ok {
		// An unreachable segment need not have a block entry.
		return p
	}
	writes := loc.writes[x]
	i := sort.Search(len(writes), func(i int) bool { return at[writes[i]].order > loc.order })
	if i == 0 {
		return loc.start
	}
	return writes[i-1]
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
	var positions indexPositions
	need := func(p *flowPoint, x *ir.Name, length int64) indexNeed {
		// Directly after a write or at a join there is no point to
		// skip. Build the block index only for longer paths.
		if p == entry || len(p.pred) != 1 || writesIndex(flow.stmt[p.pred[0]], x, nil) {
			return indexNeed{p, x, length}
		}
		if positions == nil {
			positions = flow.indexPositions(entry)
		}
		return indexNeed{positions.before(p, x), x, length}
	}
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
	access := func(at *ir.IndexExpr, p *flowPoint) indexNeed {
		length := at.X.Type().NumElem()
		return need(p, indexOperand(at.Index, length), length)
	}
	for at, p := range f.points {
		if p != nil {
			require(access(at, p))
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
				parent := require(need(prev, source, q.length))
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
		if p != nil && !proofs[access(at, p)].failed {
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
	source := indexOperand(rhs, length)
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
