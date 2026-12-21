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
	points    map[*ir.IndexExpr]*flowPoint
	endpoints map[*ir.SliceExpr]*flowPoint
	blocked   map[*ir.Name]bool
	counts    *countSites
}

// A shared node needs a proof at every occurrence. Drop it from the
// candidates when a second occurrence prevents a unique evaluation point.
func recordIndexPoint[T comparable](points map[T]*flowPoint, n T, p *flowPoint) {
	if prev, ok := points[n]; ok {
		if prev != nil {
			delete(points, n)
		} else {
			points[n] = p
		}
	}
}

func (f *indexFlow) record(n ir.Node, p *flowPoint, stmt ir.Node) {
	if f.counts != nil {
		recordIndexPoint(f.counts.points, n, p)
	}
	switch v := n.(type) {
	case *ir.IndexExpr:
		recordIndexPoint(f.points, v, p)
	case *ir.SliceExpr:
		recordIndexPoint(f.endpoints, v, p)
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
	directWrites(n, func(x *ir.Name) { f.blocked[x] = true })
}

func boundLocalIndices(fn *ir.Func, points map[*ir.IndexExpr]*flowPoint, endpoints map[*ir.SliceExpr]*flowPoint) {
	indices := indexFlow{points: points, endpoints: endpoints}
	indices.analyze(fn)
}

func (indices *indexFlow) analyze(fn *ir.Func) {
	g := newForwardGraph()
	f := g.forward
	indices.blocked = make(map[*ir.Name]bool)
	f.indices = indices
	entry := g.list(fn.Body, nil, flowTargets{})
	if !g.valid || entry == nil {
		return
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
// every intervening statement for each distinct name.
type writeBlock struct {
	start  *flowPoint
	writes map[*ir.Name][]*flowPoint
}

type writePosition struct {
	*writeBlock
	order int
}

type writePositions map[*flowPoint]writePosition

func (flow *forwardFlow) indexPositions(entry *flowPoint) writePositions {
	return flow.writePositions(entry, func(x *ir.Name) bool {
		return x.Type() != nil && x.Type().IsInteger()
	})
}

func (flow *forwardFlow) writePositions(entry *flowPoint, track func(*ir.Name) bool) writePositions {
	at := make(writePositions)
	block := func(p *flowPoint) {
		if at[p].writeBlock != nil {
			return
		}
		b := &writeBlock{start: p}
		for i := 0; ; i++ {
			at[p] = writePosition{b, i}
			next := flow.next[p]
			if len(next) != 1 || len(next[0].pred) != 1 || next[0] == entry {
				return
			}
			directWrites(flow.stmt[p], func(x *ir.Name) {
				if !track(x) {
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

// Find the point immediately after the last write to x or any of its
// backing owners strictly before p.
// Questions at the write itself must see the old value.
func (at writePositions) before(p *flowPoint, x *ir.Name, owners ...*ir.Name) *flowPoint {
	loc, ok := at[p]
	if !ok {
		// An unreachable segment need not have a block entry.
		return p
	}
	start := loc.start
	consider := func(x *ir.Name) {
		writes := loc.writes[x]
		i := sort.Search(len(writes), func(i int) bool { return at[writes[i]].order > loc.order })
		if i > 0 && at[writes[i-1]].order > at[start].order {
			start = writes[i-1]
		}
	}
	consider(x)
	for _, owner := range owners {
		consider(owner)
	}
	return start
}

// Array indices need only be in [0, length). A slice endpoint can
// affect the resulting view, so replacing it requires an exact value.
// A count keeps its runtime value. Prove it is at most len(header),
// optionally excluding negative values on failure.
type indexGoal struct {
	length      int64
	literal     *ir.BasicLit
	header      *ir.Name
	nonnegative bool
}

// A literal at the declaration is a candidate, not a proof. Every
// reaching assignment must produce that value at the slice expression.
func endpointLiteral(n ir.Node) *ir.BasicLit {
	x, ok := n.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() || !x.Type().IsInteger() {
		return nil
	}
	lit, ok := indexAssignment(x.Defn, x).(*ir.BasicLit)
	if !ok || len(lit.Init()) != 0 || !types.Identical(lit.Type(), x.Type()) || bound(lit, -1) < 0 {
		return nil
	}
	return lit
}

type indexNeed struct {
	before *flowPoint
	x      *ir.Name
	goal   indexGoal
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
	var positions writePositions
	if f.counts != nil {
		positions = flow.writePositions(entry, func(x *ir.Name) bool {
			return x.Type() != nil && (x.Type().IsInteger() || x.Type().IsSlice())
		})
	}
	need := func(p *flowPoint, x *ir.Name, goal indexGoal) indexNeed {
		// Directly after a write or at a join there is no point to
		// skip. Build the block index only for longer paths.
		if p == entry || len(p.pred) != 1 || writesIndex(flow.stmt[p.pred[0]], x, goal.header) {
			return indexNeed{p, x, goal}
		}
		if positions == nil {
			positions = flow.indexPositions(entry)
		}
		return indexNeed{positions.before(p, x, goal.header), x, goal}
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
		return need(p, indexOperand(at.Index, length), indexGoal{length: length})
	}
	for at, p := range f.points {
		if p != nil {
			require(access(at, p))
		}
	}
	type endpoint struct {
		slot  *ir.Node
		lit   *ir.BasicLit
		proof *indexProof
	}
	var endpoints []endpoint
	for at, p := range f.endpoints {
		if p == nil {
			continue
		}
		for _, slot := range []*ir.Node{&at.Low, &at.High, &at.Max} {
			if lit := endpointLiteral(*slot); lit != nil {
				q := need(p, (*slot).(*ir.Name), indexGoal{literal: lit})
				endpoints = append(endpoints, endpoint{slot, lit, require(q)})
			}
		}
	}
	if f.counts != nil {
		f.counts.require(fn, flow, entry, positions, func(p *flowPoint, x *ir.Name, goal indexGoal) *indexProof {
			return require(need(p, x, goal))
		})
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
			source, ok := q.goal.source(flow.stmt[prev], x)
			if !ok {
				fail(proof)
				break
			}
			if source != nil {
				parent := require(need(prev, source, q.goal))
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
	if f.counts != nil {
		f.counts.apply()
	}
	for at, p := range f.points {
		if p != nil && !proofs[access(at, p)].failed {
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

// Return the name whose incoming bound suffices for x after n.
// A nil name with ok means the assignment establishes the bound itself.
func (g indexGoal) source(n ir.Node, x *ir.Name) (*ir.Name, bool) {
	if g.header != nil && writesIndex(n, g.header, nil) {
		return nil, false
	}
	if !writesIndex(n, x, nil) {
		return x, true
	}
	if g.header != nil {
		buf, all := assignedCount(n, x)
		if buf != nil {
			return nil, buf == g.header && (all || !g.nonnegative)
		}
		name := countCopy(n, x)
		return name, name != nil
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
	rhs := indexAssignment(n, x)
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
