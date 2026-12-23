// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Count proofs attach to uses of the original header. A comparison
// gives a minimum length on one edge. A checked window also proves
// that the operation cannot expose spare capacity.
type countProofs struct {
	guards  map[*ir.BinaryExpr]*ir.Name
	windows lengthWindows
}

// A method may require a nonempty argument before its count is
// meaningful. Keep that obligation with the original argument, even
// through copies of the count and updates of a cursor.
type countInput struct {
	arg          ir.Node
	length       ir.OwnershipLength
	needsElement bool
}

func tupleCount(rhs ir.Nodes) countInput {
	call := errorTuple(rhs)
	if call == nil {
		return countInput{}
	}
	if arg, all := countArgument(call); arg != nil {
		return countInput{arg: arg, length: ir.OwnershipLength{Nonnegative: all}}
	}
	fact := typecheck.Target.OwnershipSummaries[errorTarget(call)]
	if !fact.ErrorResult || !fact.BoundedRead || len(call.Args) != 2 {
		return countInput{}
	}
	return countInput{arg: call.Args[1], length: ir.OwnershipLength{Nonnegative: true}, needsElement: !fact.CountAllLengths}
}

// copy returns min(len(dst), len(src)), even on overlap. Either
// header can bound the count. Prefer the destination when there is
// no requested header. The caller still checks the reaching writes.
func copyBound(v ir.Node, header *ir.Name) *ir.Name {
	cp, ok := v.(*ir.BinaryExpr)
	if !ok || cp.Op() != ir.OCOPY {
		return nil
	}
	for _, arg := range []ir.Node{cp.X, cp.Y} {
		if buf, ok := arg.(*ir.Name); ok && (header == nil || header == buf) {
			return buf
		}
	}
	return nil
}

// Keep the count, its error and its input together until the error ABI
// is lowered. A builtin copy has no negative sentinel or status.
func assignedCount(stmt ir.Node, x, header *ir.Name) countInput {
	if as, ok := stmt.(*ir.AssignStmt); ok && as.X == x {
		if buf := copyBound(as.Y, header); buf != nil {
			return countInput{arg: buf, length: ir.OwnershipLength{Nonnegative: true}}
		}
	}
	if arg, fact := lengthAssignment(stmt, x, typecheck.Target); fact != nil {
		return countInput{arg: arg, length: *fact}
	}
	as, ok := stmt.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || as.Lhs[0] != x || as.Lhs[1] == x {
		return countInput{}
	}
	return tupleCount(as.Rhs)
}

type countSites struct {
	countProofs
	points map[ir.Node]*flowPoint
	uses   []countUse
}

type countUse struct {
	site    ir.Node
	buf     *ir.Name
	proof   *valueProof
	reverse *valueProof
}

// A local count can be established entirely by assignments and guards.
// Start from uses even when no call returns a count. After a record is
// split, revisit accesses to promoted fields. The original selector
// did not have a header name to identify its reaching definitions.
func (c countProofs) recordUses(fn *ir.Func, fields promotedSlices) {
	sites := &countSites{countProofs: c, points: make(map[ir.Node]*flowPoint)}
	ir.Visit(fn, func(n ir.Node) {
		x, goal := countOperand(n)
		if fields != nil && fields[goal.header] != recordFieldSlice {
			return
		}
		if x != nil && (x.Class == ir.PAUTO || x.Class == ir.PPARAM && goal.header != nil) {
			sites.points[n] = nil
		}
	})
	if len(sites.points) != 0 {
		values := valueFlow{counts: sites}
		values.analyze(fn)
		sites.mark()
	}
}

// An index needs a strict upper bound. A one-past endpoint needs
// the same proof so adding one cannot overflow. In either case a
// negative sentinel must be excluded on all paths to this use.
func countOperand(n ir.Node) (x *ir.Name, goal valueGoal) {
	switch v := n.(type) {
	case *ir.BinaryExpr:
		switch v.Op() {
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
			value, op, k := limitOperands(v)
			if k >= 0 {
				x, _ = value.(*ir.Name)
				goal.nonnegative = k == 0 && (op == ir.OEQ || op == ir.ONE)
			}
		}
	case *ir.IndexExpr:
		if v.Op() != ir.OINDEX || len(v.Init()) != 0 {
			return
		}
		goal.header, _ = v.X.(*ir.Name)
		if goal.header == nil || !(goal.header.Type().IsSlice() || goal.header.Type().IsString()) {
			return
		}
		if cursor := beforeCursor(v.Index); cursor != nil {
			goal.minimum = 1
			return cursor, goal
		}
		x, _ = v.Index.(*ir.Name)
		goal.nonnegative, goal.strict = true, true
	case *ir.SliceExpr:
		goal.header, _ = v.X.(*ir.Name)
		if goal.header == nil {
			return
		}
		end := v.High
		if suffixWindow(v, goal.header) {
			end = v.Low
		} else if end == nil || !countWindowShape(v) {
			return
		} else if low := countWindowMinimum(v); low >= 0 {
			goal.minimum = low
		} else {
			goal.endpoint, _ = v.Low.(*ir.Name)
			if goal.endpoint == nil || goal.endpoint.Class != ir.PAUTO || !goal.endpoint.Type().IsInteger() {
				return
			}
		}
		if add, ok := end.(*ir.BinaryExpr); ok && add.Op() == ir.OADD && len(add.Init()) == 0 && integerLiteral(add.Y, 1) {
			// x < len(buf) leaves room for x+1 in an int. For a
			// narrower type the sum could wrap below the low endpoint.
			if add.Type().Size() < types.Types[types.TINT].Size() {
				return
			}
			end = add.X
			goal.strict = true
		}
		x, _ = end.(*ir.Name)
		goal.nonnegative = true
	}
	return
}

func countOrigin(n ir.Node, x *ir.Name) *ir.Name {
	buf, _ := assignedCount(n, x, nil).arg.(*ir.Name)
	return buf
}

// Reaching a count through a block must account for writes to the
// corresponding header and error, even when the count is unchanged.
func (r *reachingValues) indexCountWrites() {
	r.positions = r.flow.writePositions(r.entry, func(x *ir.Name) bool {
		return x.Type() != nil && (x.Type() == types.ErrorType || x.Type().IsInteger() || x.Type().IsSlice() || x.Type().IsString())
	})
}

func (sites *countSites) resolve(r *reachingValues) {
	r.indexCountWrites()
	r.parent = r.flow.predecessorTree(r.entry)
	fn := r.fn
	oracle := indexOracle(fn)
	for site, p := range sites.points {
		if p == nil || r.parent[p] == nil {
			continue
		}
		x, goal := countOperand(site)
		buf := goal.header
		if buf == nil {
			buf = r.candidate(p, x, countOrigin)
		}
		if buf == nil || buf.Curfn != fn || buf.IsClosureVar() || buf.Class != ir.PPARAM && buf.Class != ir.PAUTO || buf.Addrtaken() {
			continue
		}
		// A comparison publishes a fact for subsequent uses, so it still
		// needs a stable header. For a direct access, the reaching proof
		// stops at every intervening header write. Exclude hidden writes
		// that lack their own point in the graph.
		if r.blocked[buf] || goal.header == nil && oracle().Reassigned(buf) {
			continue
		}
		goal.header = buf
		use := countUse{site: site, buf: buf, proof: r.require(r.need(p, x, goal))}
		// For a[lo:hi], either hi advanced from lo or lo retreated
		// from hi. Each proof must establish both endpoints by itself.
		if goal.endpoint != nil && !goal.strict && x.Type() == types.Types[types.TINT] && goal.endpoint.Type() == x.Type() {
			reverse := valueGoal{header: buf, endpoint: x, descending: true, nonnegative: true}
			use.reverse = r.require(r.need(p, goal.endpoint, reverse))
		}
		sites.uses = append(sites.uses, use)
	}
	r.solve()
}

func (u countUse) proven() bool {
	return !u.proof.failed || u.reverse != nil && !u.reverse.failed
}

func (sites *countSites) mark() {
	for _, use := range sites.uses {
		if !use.proven() {
			continue
		}
		switch s := use.site.(type) {
		case *ir.BinaryExpr:
			sites.guards[s] = use.buf
		case *ir.IndexExpr:
			s.SetBounded(true)
		case *ir.SliceExpr:
			sites.windows[s] = use.buf
			s.SetBounded(true)
		}
	}
}

// A nonnegative width bounded by len(p[i:]) permits i += width.
// The sum cannot overflow, even when len(p) is MaxInt. This says
// nothing about progress. A decoder can return a zero width.
func cursorStep(stmt ir.Node, x *ir.Name) *ir.Name {
	var v ir.Node
	switch as := stmt.(type) {
	case *ir.AssignOpStmt:
		if as.AsOp == ir.OADD && as.X == x {
			v = as.Y
		}
	case *ir.AssignStmt:
		if add, ok := as.Y.(*ir.BinaryExpr); ok && as.X == x && add.Op() == ir.OADD && add.X == x && len(add.Init()) == 0 {
			v = add.Y
		}
	}
	width, _ := v.(*ir.Name)
	if width == x {
		return nil
	}
	return width
}

// A reverse scan uses cursor-1 both as an index and as the next
// endpoint. Only an int subtraction of one has this transfer rule.
func beforeCursor(v ir.Node) *ir.Name {
	sub, ok := v.(*ir.BinaryExpr)
	if !ok || sub.Op() != ir.OSUB || sub.Type() != types.Types[types.TINT] || len(sub.Init()) != 0 || !integerLiteral(sub.Y, 1) {
		return nil
	}
	x, _ := sub.X.(*ir.Name)
	return x
}

// A caller may copy a count before testing its source or test a
// snapshot after the original was reassigned. Follow both reaching
// values independently. Matching names at different points is not
// evidence that the two values are equal.
func (r *reachingValues) countWitness(from, to *flowPoint) *ir.Name {
	edges := r.flow.next[from]
	if len(edges) != 2 || edges[0] == edges[1] {
		return nil
	}
	pred := r.flow.predicate[from]
	if test, ok := pred.(*ir.BinaryExpr); ok {
		value, _, _ := limitOperands(test)
		if x, ok := value.(*ir.Name); ok && x.Type() == types.Types[types.TINT] &&
			r.localWitness(x) && nonnegativeCount(test, edges[0] == to, x) {
			return x
		}
	}
	err, tag, nonnil := errorTest(pred)
	if tag == "" && nonnil == (edges[1] == to) && r.localWitness(err) && err.Type() == types.ErrorType {
		return err
	}
	return nil
}

// A successful status must belong to the exact call assigning the
// count. Both kinds of witnesses survive simple copies and swaps.
// Every other write kills the fact for the preceding generation.
func (r *reachingValues) followWitness(g *valueGoal, stmt ir.Node, x *ir.Name) {
	w := g.witness
	if w == nil || !writesIndex(stmt, w, nil) {
		return
	}
	if as, ok := stmt.(*ir.AssignListStmt); ok && w.Type() == types.ErrorType && as.Op() == ir.OAS2 &&
		len(as.Lhs) == 2 && as.Lhs[0] == x && as.Lhs[1] == w && tupleCount(as.Rhs).arg != nil {
		g.nonnegative = false
	} else if y := copiedName(stmt, w); r.localWitness(y) {
		g.witness = y
		return
	}
	g.witness = nil
}

func (r *reachingValues) localWitness(x *ir.Name) bool {
	return x != nil && x.Curfn == r.fn && x.Class == ir.PAUTO && !x.Addrtaken() && !x.IsClosureVar() && !r.blocked[x]
}

func (g *valueGoal) countSource(n ir.Node, x *ir.Name) (*ir.Name, bool) {
	// A literal still needs a proof for the header on this path.
	// An index consumes one more element than a slice endpoint.
	if g.endpoint == nil && !g.progress {
		v := assignmentValue(n, x)
		if k := bound(v, -1); k >= 0 && k >= g.minimum && len(v.Init()) == 0 {
			if g.offset != nil {
				return nil, k == 0 && !g.strict
			}
			if g.strict {
				if k == math.MaxInt64 {
					return nil, false
				}
				k++
			}
			return g.requireLength(k)
		}
	}
	if g.minimum > 0 {
		// The lower bound must apply to the same count or cursor.
		// A previous iteration cannot establish it for a new value.
		y := copiedName(n, x)
		return y, y != nil
	}
	v := assignmentValue(n, x)
	if (g.endpoint == nil || g.descending) && g.offset == nil && !g.progress {
		from := beforeCursor(v)
		if as, ok := n.(*ir.AssignOpStmt); ok && as.AsOp == ir.OSUB && as.X == x && x.Type() == types.Types[types.TINT] && integerLiteral(as.Y, 1) {
			from = x
		}
		if from != nil {
			// 0 < from <= len(header) implies both that subtraction
			// cannot wrap and that from-1 is a valid index.
			g.strict, g.nonnegative, g.minimum, g.witness = false, false, 1, nil
			return from, true
		}
		if g.descending {
			y := copiedName(n, x)
			return y, y != nil
		}
		if currentLength(v, g.header) {
			return nil, !g.strict
		}
	}
	// Recognize a call tuple before considering the temporary holding
	// its second or subsequent result as a local copy.
	input := assignedCount(n, x, g.header)
	if input.arg == nil {
		name := copiedName(n, x)
		return name, name != nil
	}
	// Only copies and monotone advances preserve a lower endpoint.
	if g.endpoint != nil || !g.satisfiedBy(input.length) {
		return nil, false
	}
	if g.offset == nil {
		if input.arg != g.header {
			return nil, false
		}
		if input.needsElement {
			return g.requireLength(1)
		}
		return nil, true
	}
	s, ok := input.arg.(*ir.SliceExpr)
	if !ok || s.Op() != ir.OSLICE && s.Op() != ir.OSLICESTR || len(s.Init()) != 0 || s.X != g.header || s.High != nil || s.Max != nil {
		return nil, false
	}
	if g.progress && !s.Bounded() {
		return nil, false
	}
	if s.Low == g.offset {
		if input.needsElement {
			cursor := g.offset
			*g = valueGoal{header: g.header, strict: true, nonnegative: true}
			return cursor, true
		}
		return nil, true
	}
	// Index analysis may have folded the endpoint to a literal before
	// we saw the call. Prove the cursor had exactly that value at the
	// call, including on paths that do not execute the loop body.
	lit, ok := s.Low.(*ir.BasicLit)
	if input.needsElement || !ok || bound(lit, -1) < 0 || len(lit.Init()) != 0 {
		return nil, false
	}
	cursor := g.offset
	*g = valueGoal{literal: lit}
	return cursor, true
}

// Normalize either order of comparison to x op len(p). Both operands
// must denote current values, without any attached evaluation.
func lengthComparison(test *ir.BinaryExpr) (x, p *ir.Name, op ir.Op) {
	if len(test.Init()) != 0 {
		return nil, nil, 0
	}
	op = test.Op()
	switch op {
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
	default:
		return nil, nil, 0
	}
	left, right := test.X, test.Y
	if left.Op() == ir.OLEN {
		left, right = right, left
		op = commuteComparison(op)
	}
	if right.Op() != ir.OLEN || len(right.Init()) != 0 {
		return nil, nil, 0
	}
	x, _ = left.(*ir.Name)
	p, _ = right.(*ir.UnaryExpr).X.(*ir.Name)
	return x, p, op
}

// A strict comparison proves an upper bound outright. Excluding
// equality only reduces a strict obligation to a closed one. In that
// case the caller still needs an independent proof of x <= len(p).
func (f *forwardFlow) countUpper(from, to *flowPoint, x *ir.Name, g *valueGoal) {
	test, ok := f.predicate[from].(*ir.BinaryExpr)
	next := f.next[from]
	if !ok || len(next) != 2 || next[0] == next[1] {
		return
	}
	index, header, op := lengthComparison(test)
	if index != x || header != g.header {
		return
	}
	yes := next[0] == to
	switch {
	case yes && op == ir.OLT || !yes && op == ir.OGE:
		g.upper = true
		g.strict = false
	case yes && op == ir.ONE || !yes && op == ir.OEQ:
		g.strict = false
	case !g.strict && (yes && (op == ir.OLE || op == ir.OEQ) || !yes && (op == ir.OGT || op == ir.ONE)):
		g.upper = true
	}
}

func (g *valueGoal) requireLength(minimum int64) (*ir.Name, bool) {
	if minimum == 0 {
		return nil, true
	}
	header := g.header
	*g = valueGoal{sizeAtLeast: minimum}
	return header, true
}

// A guard may establish the bound directly on a header or on the
// integer used to allocate it. A write before this use forces a new
// proof, even when the guard and use are in the same loop.
func (f *forwardFlow) sizeEdge(from, to *flowPoint, x *ir.Name, minimum int64) bool {
	if x.Type().IsInteger() {
		return f.countEdge(from, to, x, minimum)
	}
	edges := f.next[from]
	if len(edges) != 2 || edges[0] == edges[1] {
		return false
	}
	header, yes, no := lengthBounds(f.predicate[from])
	return header == x && (edges[0] == to && yes >= minimum || edges[1] == to && no >= minimum)
}

// Trace a minimum length to the allocation, following header copies
// and length operands. Reslicing to capacity preserves the lower bound.
func sizeSource(n ir.Node, x *ir.Name, minimum int64) (*ir.Name, bool) {
	v := assignmentValue(n, x)
	if v == nil || len(v.Init()) != 0 {
		return nil, false
	}
	if x.Type().IsSlice() {
		switch a := v.(type) {
		case *ir.CompLitExpr:
			return nil, a.Op() == ir.OSLICELIT && a.Len >= minimum
		case *ir.SliceExpr:
			src, ok := a.X.(*ir.Name)
			if ok && a.Op() == ir.OSLICE && a.Low == nil && a.Max == nil && sliceCapacity(a.High, src) {
				return src, true
			}
		case *ir.CallExpr:
			if a.Op() != ir.OAPPEND || len(a.Args) < 2 {
				return nil, false
			}
			if !a.IsDDD {
				return nil, int64(len(a.Args)-1) >= minimum
			}
			v = a.Args[1]
		}
		if m, ok := v.(*ir.MakeExpr); ok && m.Op() == ir.OMAKESLICE && len(m.Init()) == 0 {
			v = m.Len
		}
	}
	if y, ok := v.(*ir.Name); ok && (y.Type().IsSlice() || y.Type() == types.Types[types.TINT]) {
		return y, true
	}
	return nil, sizeAtLeast(v, minimum)
}

// min needs every operand to meet the bound. max needs only one.
// Do not propagate through arithmetic that could wrap.
func sizeAtLeast(n ir.Node, minimum int64) bool {
	if n == nil || len(n.Init()) != 0 || n.Type() != types.Types[types.TINT] {
		return false
	}
	if n.Op() == ir.OMIN || n.Op() == ir.OMAX {
		all := n.Op() == ir.OMIN
		for _, arg := range n.(*ir.CallExpr).Args {
			if sizeAtLeast(arg, minimum) != all {
				return !all
			}
		}
		return all
	}
	return bound(n, -1) >= minimum
}
