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

// A copy can advance a cursor if either operand fits in the remaining
// space. Check both against the same incoming state. An operand may
// be a direct suffix, a folded cut, or a previously saved window.
func (r *reachingValues) copyStep(proof *valueProof, at *flowPoint, cp *ir.BinaryExpr, g valueGoal) bool {
	if g.progress || g.strict || g.minimum != 0 || g.endpoint != nil || len(cp.Init()) != 0 {
		return false
	}
	var first valueNeed
	for _, arg := range [...]ir.Node{cp.X, cp.Y} {
		var need valueNeed
		switch v := arg.(type) {
		case *ir.Name:
			if v.Class != ir.PAUTO || v == g.header || !view(v.Type()) {
				continue
			}
			need = r.need(at, v, valueGoal{header: g.header, offset: g.offset, window: true})
		case *ir.SliceExpr:
			if !suffixWindow(v, g.header) || v.High != nil {
				continue
			}
			if v.Low == g.offset {
				return true
			}
			lit, ok := v.Low.(*ir.BasicLit)
			if !ok || bound(lit, -1) < 0 {
				continue
			}
			need = r.need(at, g.offset, valueGoal{literal: lit})
		default:
			continue
		}
		if first.x != nil {
			return r.either(proof, first, need)
		}
		first = need
	}
	return first.x != nil && r.dependOn(proof, first)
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
	if !ok || as.Op() != ir.OAS2 {
		return countInput{}
	}
	// Error lowering splits the status and may leave several counts
	// reaching the same cursor. Validate the lowered binding on each
	// path before meeting it with other calls or copies. A status test
	// on one predecessor cannot discharge another's sign obligation.
	if len(as.Lhs) == 3 && as.Lhs[0] == x && x.Defn == as && x.Curfn != nil {
		if b, ok := boundCountResult(x.Curfn, x, header); ok && b.def == as {
			return countInput{arg: b.buf, length: ir.OwnershipLength{Nonnegative: b.alwaysNonnegative}}
		}
		return countInput{}
	}
	if len(as.Lhs) != 2 || as.Lhs[0] != x || as.Lhs[1] == x {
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
	if fields == nil {
		c.searchWindows(fn)
	}
	sites := &countSites{countProofs: c, points: make(map[ir.Node]*flowPoint)}
	ir.Visit(fn, func(n ir.Node) {
		x, goal := boundsOperand(n)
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

// boundsOperand asks only whether the access is safe. A failed search
// may give a valid cut of zero but cannot establish loop progress.
// Keep countOperand's stronger sign requirement for drain proofs.
func boundsOperand(n ir.Node) (*ir.Name, valueGoal) {
	x, goal := countOperand(n)
	h := goal.header
	if h == nil {
		return x, goal
	}
	if x != nil {
		_, slice := n.(*ir.SliceExpr)
		goal.onePast = slice && goal.strict && goal.endpoint == nil && goal.minimum == 0 && x.Type() == types.Types[types.TINT]
		return x, goal
	}

	// An endpoint relative to the current length needs a minimum
	// length on this path, even if a loop updates the header. Reuse
	// the window proof for the ordering of all slice bounds.
	var minimum int64
	switch v := n.(type) {
	case *ir.IndexExpr:
		minimum = endOffset(v.Index, h)
	case *ir.SliceExpr:
		minimum = max(endOffset(v.Low, h), endOffset(v.High, h))
		if minimum > 0 {
			if _, ok := endWindow(v, h, extent{minimum, minimum}); !ok {
				return nil, goal
			}
		}
	}
	if minimum > 0 {
		return h, valueGoal{header: h, sizeAtLeast: minimum}
	}
	return nil, goal
}

// An index needs a strict upper bound. A one-past endpoint needs
// the same proof so adding one cannot overflow.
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
		// A remaining prefix has the same ordering obligation as
		// the corresponding unread interval. Keep both endpoints
		// attached to this generation of the header.
		if sub, ok := end.(*ir.BinaryExpr); ok && sub == v.High && sub.Op() == ir.OSUB &&
			len(sub.Init()) == 0 && sub.Type() == types.Types[types.TINT] && goal.endpoint == nil && goal.minimum == 0 {
			hi, _ := sub.X.(*ir.Name)
			used, _ := sub.Y.(*ir.Name)
			if hi != nil && used != nil && hi.Class == ir.PAUTO && hi.Type() == sub.Type() && used.Type() == sub.Type() {
				return used, valueGoal{header: goal.header, endpoint: hi, descending: true, nonnegative: true}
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
		x, goal := boundsOperand(site)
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
		if goal.sizeAtLeast != 0 {
			// Follow the current definition of the header itself.
			goal.header = nil
		} else {
			goal.header = buf
		}
		use := countUse{site: site, buf: buf, proof: r.require(r.need(p, x, goal))}
		// For a[lo:hi], either hi advanced from lo or lo retreated
		// from hi. Each proof must establish both endpoints by itself.
		if goal.endpoint != nil && !goal.descending && !goal.strict && x.Type() == types.Types[types.TINT] && goal.endpoint.Type() == x.Type() {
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
	return cursorDelta(stmt, x, ir.OADD)
}

// Match both x op= width and x = x op width. The sign and range
// obligations depend on the operation, not the spelling.
func cursorDelta(stmt ir.Node, x *ir.Name, op ir.Op) *ir.Name {
	var v ir.Node
	switch as := stmt.(type) {
	case *ir.AssignOpStmt:
		if as.AsOp == op && as.X == x {
			v = as.Y
		}
	case *ir.AssignStmt:
		if add, ok := as.Y.(*ir.BinaryExpr); ok && as.X == x && add.Op() == op && add.X == x && len(add.Init()) == 0 {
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
		// A backward loop often starts at len(s)-1 and stops at
		// -1. When a later guard proves the sign, only the upper
		// bound is needed. The operand of a decrement must still
		// be nonnegative to exclude wrapping from MinInt.
		allowEnd := g.endpoint == nil && (!g.nonnegative || g.onePast && g.strict)
		if allowEnd && endOffset(v, g.header) == 1 {
			return nil, true
		}
		from := beforeCursor(v)
		if as, ok := n.(*ir.AssignOpStmt); ok && as.AsOp == ir.OSUB && as.X == x && x.Type() == types.Types[types.TINT] && integerLiteral(as.Y, 1) {
			from = x
		}
		if from != nil {
			if allowEnd {
				*g = valueGoal{header: g.header, nonnegative: true}
				return from, true
			}
			// 0 < from <= len(header) implies both that subtraction
			// cannot wrap and that from-1 is a valid index.
			g.strict, g.nonnegative, g.minimum, g.witness = false, false, 1, nil
			return from, true
		}
		if g.descending && !g.strict {
			// A count returned for a prefix cannot exceed its high
			// endpoint. Still prove that endpoint against len, since a
			// successful slice may have extended into spare capacity.
			input := assignedCount(n, x, g.header)
			if s, ok := input.arg.(*ir.SliceExpr); ok && s.Op() == ir.OSLICE && len(s.Init()) == 0 &&
				s.X == g.header && s.High == g.endpoint && s.Max == nil && (s.Low == nil || integerLiteral(s.Low, 0)) &&
				!input.needsElement && g.satisfiedBy(input.length) {
				end := g.endpoint
				*g = valueGoal{header: g.header, nonnegative: true}
				return end, true
			}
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
	// A helper may save the remaining window in a local header and
	// shorten it before dispatch. Bounds transfer through shortening.
	// Neither a positive length nor progress does.
	if window, ok := input.arg.(*ir.Name); ok && window.Class == ir.PAUTO && window != g.header && view(window.Type()) && !input.needsElement && !g.strict && !g.progress && !writesIndex(n, window, nil) {
		*g = valueGoal{header: g.header, offset: g.offset, window: true}
		return window, true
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

// Follow the window back to its defining suffix. Every intermediate
// cut must satisfy its own bounds against the header before that cut.
// The count proof cannot rely on the slice having spare capacity.
func (r *reachingValues) windowSource(proof *valueProof, at *flowPoint, window *ir.Name, goal valueGoal) bool {
	stmt := r.flow.stmt[at]
	if writesIndex(stmt, goal.header, goal.offset) {
		return false
	}
	if !writesIndex(stmt, window, nil) {
		return r.depend(proof, at, window, goal)
	}
	as, ok := stmt.(*ir.AssignStmt)
	if !ok || len(as.Init()) != 0 && !recordDecl(as, window) {
		return false
	}
	s, ok := as.Y.(*ir.SliceExpr)
	if !ok || s.Op() != ir.OSLICE || len(s.Init()) != 0 || s.Max != nil {
		return false
	}
	if s.X == goal.header && s.Low == goal.offset && s.High == nil {
		return true
	}
	if !selfPrefix(as, window) {
		return false
	}
	hi, ok := s.High.(*ir.Name)
	if !ok || !hi.Type().IsInteger() {
		return false
	}
	return r.depend(proof, at, hi, valueGoal{header: window, nonnegative: true}) && r.depend(proof, at, window, goal)
}

// A slice length already fits in int. A signed conversion that cannot
// narrow it preserves the exact value, including on 32-bit targets.
func lengthOperand(n ir.Node) ir.Node {
	if conv, ok := n.(*ir.ConvExpr); ok && (conv.Op() == ir.OCONV || conv.Op() == ir.OCONVNOP) && len(conv.Init()) == 0 &&
		conv.X.Op() == ir.OLEN && conv.Type().IsInteger() && conv.Type().IsSigned() && conv.Type().Size() >= types.Types[types.TINT].Size() {
		return conv.X
	}
	return n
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
	left, right := lengthOperand(test.X), lengthOperand(test.Y)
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
	if minimum == 0 && (n.Op() == ir.OLEN || n.Op() == ir.OCAP || n.Op() == ir.OCOPY) {
		return true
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
