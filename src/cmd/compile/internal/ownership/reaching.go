// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"sort"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A use reads a value before the surrounding assignment commits.
// Each analysis records its own evaluation sites on the same graph.
type valueFlow struct {
	rangeOwner *ir.Func // optional induction model, never emitted
	switchCase func(*flowPoint, ir.Node, ir.Node)
	loops      map[*ir.ForStmt]loopEdges
	points     map[*ir.IndexExpr]*flowPoint
	endpoints  map[*ir.SliceExpr]*flowPoint
	blocked    map[*ir.Name]bool
	counts     *countSites
	functions  *functionSites
}

// A shared node needs a proof at every occurrence. Drop it from the
// candidates when a second occurrence prevents a unique evaluation point.
func recordValuePoint[T comparable](points map[T]*flowPoint, n T, p *flowPoint) {
	if prev, ok := points[n]; ok {
		if prev != nil {
			delete(points, n)
		} else {
			points[n] = p
		}
	}
}

func (f *valueFlow) record(n ir.Node, p *flowPoint, stmt ir.Node) {
	if call, ok := n.(*ir.CallExpr); ok && f.functions != nil {
		recordValuePoint(f.functions.points, call, p)
	}
	if f.counts != nil {
		recordValuePoint(f.counts.points, n, p)
	}
	switch v := n.(type) {
	case *ir.IndexExpr:
		recordValuePoint(f.points, v, p)
	case *ir.SliceExpr:
		recordValuePoint(f.endpoints, v, p)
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

func (f *valueFlow) blockWrites(n ir.Node) {
	directWrites(n, func(x *ir.Name) { f.blocked[x] = true })
}

func boundLocalIndices(fn *ir.Func, points map[*ir.IndexExpr]*flowPoint, endpoints map[*ir.SliceExpr]*flowPoint) {
	values := valueFlow{points: points, endpoints: endpoints}
	values.analyze(fn)
}

func (values *valueFlow) analyze(fn *ir.Func) {
	r := values.graph(fn, nil)
	if r == nil {
		return
	}
	switch {
	case values.functions != nil:
		values.functions.resolve(r)
	case values.counts != nil:
		values.counts.resolve(r)
	default:
		values.proveIndices(r)
	}
}

func (values *valueFlow) graph(fn *ir.Func, events map[ir.Node]*flowPoint) *reachingValues {
	// Preserve both edges of a final conditional, including fallthrough.
	return values.region(fn, events, func(g *flowGraph) *flowPoint {
		return g.list(fn.Body, new(flowPoint), flowTargets{})
	})
}

func (values *valueFlow) region(fn *ir.Func, events map[ir.Node]*flowPoint, build func(*flowGraph) *flowPoint) *reachingValues {
	g := newForwardGraph()
	f := g.forward
	f.events = events
	values.blocked = make(map[*ir.Name]bool)
	f.values = values
	entry := build(g)
	if !g.valid || entry == nil {
		return nil
	}
	// An initializer inside an operand may run after an earlier operand
	// has read the same local. Do not assume it runs before every read.
	for _, lists := range f.initializers {
		for _, init := range lists {
			ir.VisitList(init.body, values.blockWrites)
		}
	}
	return &reachingValues{fn: fn, flow: f, entry: entry, blocked: values.blocked, proofs: make(map[valueNeed]*valueProof)}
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
// optionally excluding negative values on failure. A function operand
// requires the same declaration on every incoming path.
type valueGoal struct {
	length      int64
	prefix      *ir.Name // immutable logical length of a partially filled array
	literal     *ir.BasicLit
	staticError bool // a nil error or package sentinel on every path
	header      *ir.Name
	endpoint    *ir.Name // other endpoint of an ordered window
	offset      *ir.Name // count measured on header[offset:]
	window      bool     // len(x) is at most len(header[offset:])
	witness     *ir.Name // checked nonnegative count or nil status on this path
	descending  bool     // the cursor must not exceed endpoint
	allocation  *ir.Name // exact count used at allocation
	sizeAtLeast int64    // required minimum slice length or allocation count
	minimum     int64    // lower endpoint or the operand required for a decrement
	nonnegative bool
	onePast     bool // permit -1 as the index just before the first element
	strict      bool
	upper       bool // an edge has established the required upper bound
	lowerOnly   bool // header no longer relevant, prove x >= minimum
	progress    bool
	target      *ir.Name
	limit       *lengthLimitProof
}

type valueNeed struct {
	before *flowPoint
	x      *ir.Name
	goal   valueGoal
}

type valueProof struct {
	users  []proofUse
	failed bool
}

// A use normally requires its proof unconditionally. A pair of
// alternatives on one edge fails only when both proofs fail.
type proofUse struct {
	user, alternative *valueProof
}

type reachingValues struct {
	scans     map[ir.Node]*ir.Name
	fn        *ir.Func
	flow      *forwardFlow
	entry     *flowPoint
	blocked   map[*ir.Name]bool
	positions writePositions
	parent    map[*flowPoint]*flowPoint
	proofs    map[valueNeed]*valueProof
	work      []valueNeed
}

// A straight-line block can skip the intervening statements. The
// index must include writes to the backing header as well as x.
func (r *reachingValues) need(p *flowPoint, x *ir.Name, goal valueGoal) valueNeed {
	// The tested value and the count must coincide at the same
	// program point. The upper bound still needs its own proof.
	if x != nil && x == goal.witness && x.Type() == types.Types[types.TINT] {
		goal.nonnegative, goal.witness = false, nil
	}
	// Reaching the other endpoint proves equality at this point.
	if x != nil && x == goal.endpoint {
		goal.joinEndpoints()
	}
	if p != r.entry && len(p.pred) == 1 && !writesIndex(r.flow.stmt[p.pred[0]], x, goal.header) && !goal.invalidated(r.flow.stmt[p.pred[0]]) {
		if r.positions == nil {
			r.positions = r.flow.indexPositions(r.entry)
		}
		p = r.positions.before(p, x, goal.header, goal.endpoint, goal.offset, goal.witness, goal.allocation)
	}
	return valueNeed{p, x, goal}
}

func (r *reachingValues) require(q valueNeed) *valueProof {
	if proof := r.proofs[q]; proof != nil {
		return proof
	}
	proof := new(valueProof)
	r.proofs[q] = proof
	r.work = append(r.work, q)
	return proof
}

func (g valueGoal) invalidated(n ir.Node) bool {
	// The same declaration can execute on a later loop iteration.
	// An older allocation used an earlier value of that count.
	return g.allocation != nil && writesIndex(n, g.allocation, nil) ||
		(g.endpoint != nil || g.offset != nil) && writesIndex(n, g.endpoint, g.offset)
}

// Equality discharges the ordering requirement. The common value
// still needs its own proof of membership in [0, len(header)].
func (g *valueGoal) joinEndpoints() {
	g.endpoint = nil
	g.descending = false
	g.nonnegative = true
}

func (r *reachingValues) depend(proof *valueProof, at *flowPoint, x *ir.Name, goal valueGoal) bool {
	return r.dependOn(proof, r.need(at, x, goal))
}

func (r *reachingValues) dependOn(proof *valueProof, need valueNeed) bool {
	parent := r.require(need)
	if parent.failed {
		return false
	}
	parent.users = append(parent.users, proofUse{user: proof})
	return true
}

// Keep disjunction local to one edge. Memoizing the alternatives
// independently avoids enumerating subsets of guards around a loop.
func (r *reachingValues) either(user *valueProof, a, b valueNeed) bool {
	x, y := r.require(a), r.require(b)
	x.users = append(x.users, proofUse{user, y})
	y.users = append(y.users, proofUse{user, x})
	return !x.failed || !y.failed
}

// Walk backwards only as far as the reaching assignments. A copy needs
// the incoming value of its source. A loop can carry a requirement
// around a cycle, but every path into it must establish the bound.
// Propagate failures to all dependent uses before marking any access.
func (r *reachingValues) solve() {
	var failed []*valueProof
	fail := func(proof *valueProof) {
		if !proof.failed {
			proof.failed = true
			failed = append(failed, proof)
		}
	}
	for len(r.work) > 0 {
		q := r.work[len(r.work)-1]
		r.work = r.work[:len(r.work)-1]
		proof := r.proofs[q]
		p, x := q.before, q.x
		local := x.Class == ir.PAUTO || q.goal.limit != nil && x.Class == ir.PPARAMOUT || (q.goal.lowerOnly || q.goal.sizeAtLeast > 0 || q.goal.header != nil || q.goal.length > 0) && x.Class == ir.PPARAM
		if p == r.entry || len(p.pred) == 0 || r.parent != nil && r.parent[p] == nil || x.Curfn != r.fn || !local ||
			x.IsClosureVar() || x.Addrtaken() || x.AutoTemp() || r.blocked[x] {
			fail(proof)
			continue
		}
		for _, prev := range p.pred {
			// Lowering may leave a continuation after a terminating
			// return. Only incoming paths from the entry contribute to
			// a reachable use. The entry itself has a nil parent.
			if _, reachable := r.parent[prev]; r.parent != nil && !reachable {
				continue
			}
			goal := q.goal
			if goal.window {
				if !r.windowSource(proof, prev, x, goal) {
					fail(proof)
					break
				}
				continue
			}
			if goal.lowerOnly {
				if r.flow.countEdge(prev, p, x, goal.minimum) {
					continue
				}
				stmt := r.flow.stmt[prev]
				from := x
				if writesIndex(stmt, x, nil) {
					if sizeAtLeast(assignmentValue(stmt, x), goal.minimum) {
						continue
					}
					from = copiedName(stmt, x)
				}
				if from == nil || !r.depend(proof, prev, from, goal) {
					fail(proof)
					break
				}
				continue
			}
			if goal.sizeAtLeast > 0 && r.flow.sizeEdge(prev, p, x, goal.sizeAtLeast) {
				continue
			}
			if (goal.nonnegative || goal.minimum > 0) && !goal.progress && r.flow.countEdge(prev, p, x, goal.minimum) {
				goal.nonnegative, goal.minimum, goal.witness = false, 0, nil
			}
			if goal.length > 0 {
				goal.upper = goal.upper || r.flow.indexUpper(prev, p, x, goal.length, goal.prefix)
				if goal.upper && !goal.nonnegative {
					continue
				}
			}
			stmt := r.flow.stmt[prev]
			if goal.header != nil && goal.offset == nil && goal.endpoint == nil && !goal.progress {
				r.flow.countUpper(prev, p, x, &goal)
				if goal.upper && !goal.nonnegative && goal.minimum == 0 {
					continue
				}
				if goal.upper && writesIndex(stmt, x, nil) {
					// The comparison after this store proved the upper
					// bound of its result. Only a lower bound remains.
					// Copies preserve the tested value. Never pass the
					// comparison through an arithmetic operation.
					if sizeAtLeast(assignmentValue(stmt, x), goal.minimum) {
						continue
					}
					if copiedName(stmt, x) == nil {
						goal.upper = false
					}
				}
			}
			if goal.header != nil && goal.nonnegative && !goal.progress {
				if checked := r.countWitness(prev, p); checked != nil {
					// The predicate reads a local. Its initializers have
					// separate points and must precede both alternatives.
					if goal.witness != nil && goal.witness != checked {
						other := goal
						other.witness = checked
						if !r.either(proof, r.need(prev, x, goal), r.need(prev, x, other)) {
							fail(proof)
							break
						}
						continue
					}
					goal.witness = checked
				}
				r.followWitness(&goal, stmt, x)
			}
			// A scan may save the other endpoint before moving x.
			// Both copies must describe the same generation. A tuple
			// store might change x at the same time.
			if other := goal.endpoint; other != nil {
				if as, ok := stmt.(*ir.AssignStmt); ok && as.X == other && as.Y == x &&
					other.Curfn == r.fn && !r.blocked[other] && !other.Addrtaken() && !other.IsClosureVar() {
					goal.joinEndpoints()
				}
			}
			if goal.invalidated(stmt) {
				fail(proof)
				break
			}
			if step, ok := stmt.(*ir.AssignOpStmt); ok && step.X == x && r.scanStep(step, goal) {
				// An incoming count in [0,len] stays there after a step below
				// len. Prove the incoming count too, including a zero-trip path.
				goal.upper = false
				if !r.depend(proof, prev, x, goal) {
					fail(proof)
					break
				}
				continue
			}
			if goal.header != nil && goal.offset == nil && !goal.descending && !goal.strict && goal.minimum == 0 {
				// A nonnegative count taken from a prefix can be
				// subtracted from its endpoint without underflow.
				if goal.endpoint == nil && !goal.progress && x.Type() == types.Types[types.TINT] && stmt != nil && len(stmt.Init()) == 0 {
					if used := cursorDelta(stmt, x, ir.OSUB); used != nil && used.Type() == x.Type() {
						remaining := valueGoal{header: goal.header, endpoint: x, descending: true, nonnegative: true}
						if !r.depend(proof, prev, used, remaining) {
							fail(proof)
							break
						}
						continue
					}
				}
				if width := cursorStep(stmt, x); width != nil {
					// Before committing the addition, prove both operands against
					// the same header and the same generation of the cursor.
					goal.nonnegative = true
					step := valueGoal{header: goal.header, offset: x, nonnegative: true}
					if !r.depend(proof, prev, x, goal) || !r.depend(proof, prev, width, step) {
						fail(proof)
						break
					}
					continue
				}
			}
			if as, ok := stmt.(*ir.AssignStmt); ok && as.X == x && goal.offset != nil && goal.header != nil {
				if cp, ok := as.Y.(*ir.BinaryExpr); ok && cp.Op() == ir.OCOPY {
					if !r.copyStep(proof, prev, cp, goal) {
						fail(proof)
						break
					}
					continue
				}
			}
			source, ok := goal.source(stmt, x, prev)
			if !ok || source != nil && !r.depend(proof, prev, source, goal) {
				fail(proof)
				break
			}
		}
	}
	for len(failed) != 0 {
		proof := failed[len(failed)-1]
		failed = failed[:len(failed)-1]
		for _, use := range proof.users {
			if use.alternative == nil || use.alternative.failed {
				fail(use.user)
			}
		}
	}
}

func allProven(proofs []*valueProof) bool {
	for _, proof := range proofs {
		if proof.failed {
			return false
		}
	}
	return true
}

// A unit increment after i < len(s) cannot wrap. The comparison
// must cover the same index and header at the post, including continue
// paths. This is an endpoint proof, never proof of a valid subscript.
func (r *reachingValues) scanStep(step *ir.AssignOpStmt, g valueGoal) bool {
	if g.strict || g.progress || g.minimum != 0 || g.endpoint != nil || g.offset != nil || g.witness != nil || g.onePast || g.descending {
		return false
	}
	input := g.header
	if g.limit != nil && g.limit.stable {
		input = g.limit.input
	}
	if input == nil || input.Addrtaken() || input.IsClosureVar() || r.blocked[input] {
		return false
	}
	if r.scans == nil {
		r.scans = scanHeaders(r.fn)
	}
	return r.scans[step] == input
}

// Only a unique post can inherit the comparison at its loop head.
// Record other occurrences too, so sharing a node cannot transfer a
// bound to an unrelated increment.
func scanHeaders(fn *ir.Func) map[ir.Node]*ir.Name {
	headers := make(map[ir.Node]*ir.Name)
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		if _, ok := n.(*ir.AssignOpStmt); ok {
			_, seen := headers[n]
			headers[n] = nil
			if loop, ok := w.parent.(*ir.ForStmt); ok && !seen && loop.Post == n {
				if i := scanIndex(fn, loop); i != nil {
					index, header, op := lengthComparison(loop.Cond.(*ir.BinaryExpr))
					if header != nil && op == ir.OLT && index == i && !writesIndices(loop.Body, header, nil) {
						headers[n] = header
					}
				}
			}
		}
		return w.children(n)
	}
	w.visit(fn)
	return headers
}

// Return the name whose incoming value suffices for x after n.
// A nil name with ok means the assignment establishes the fact itself.
// Each edge has its own goal, which can change along a copy or projection.
func (g *valueGoal) source(n ir.Node, x *ir.Name, at *flowPoint) (*ir.Name, bool) {
	if g.header != nil && writesIndex(n, g.header, nil) {
		// A later test already compared x with the new header. The
		// remaining sign check may precede the header's declaration,
		// e.g. when a loop forms a different suffix on each iteration.
		// Carry only that scalar obligation across the declaration.
		if g.upper && g.offset == nil && g.endpoint == nil && !g.progress && !writesIndex(n, x, nil) {
			*g = valueGoal{lowerOnly: true, minimum: g.minimum}
			return x, true
		}
		// A self-append preserves every numerical upper bound on
		// the old length, even when it moves the backing store.
		// This transports no borrow or proof of forward progress.
		as, ok := n.(*ir.AssignStmt)
		if !ok || g.progress || !selfAppend(as, g.header) {
			// Replacing a header kills bounds relative to its old
			// length. Zero is an endpoint of every new slice. Prove
			// membership in [0, 1) independently of either header.
			if g.strict || g.minimum != 0 || g.endpoint != nil || g.offset != nil || g.progress || writesIndex(n, x, nil) {
				return nil, false
			}
			*g = valueGoal{length: 1, nonnegative: true}
			return x, true
		}
	}
	if !writesIndex(n, x, nil) {
		return x, true
	}
	if g.staticError {
		v := assignmentValue(n, x)
		if v == nil || len(v.Init()) != 0 {
			return nil, false
		}
		if _, ok := sentinelName(v); ok || ir.IsNil(v) {
			return nil, true
		}
		y, ok := v.(*ir.Name)
		return y, ok && errorLocal(y)
	}
	if g.allocation != nil {
		if source := sliceCountSource(n, x); source != nil {
			return nil, source == g.allocation
		}
		y := copiedName(n, x)
		return y, y != nil
	}
	if g.sizeAtLeast > 0 {
		return sizeSource(n, x, g.sizeAtLeast)
	}
	if g.limit != nil {
		return g.lengthSource(n, x, at)
	}
	if g.header != nil {
		return g.countSource(n, x)
	}
	if g.target != nil {
		// A channel creation establishes its own identity. A later
		// assignment to the same variable is a different generation.
		if g.target.Class == ir.PAUTO && g.target.Type().IsChan() && n == g.target.Defn {
			return nil, true
		}
		y := copiedName(n, x)
		if y == nil || y.Class == ir.PFUNC || y.Class == ir.PPARAM {
			return nil, y == g.target
		}
		return y, true
	}
	return g.indexSource(n, x)
}

func assignmentValue(n ir.Node, x *ir.Name) ir.Node {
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

func copiedName(stmt ir.Node, x *ir.Name) *ir.Name {
	v := assignmentValue(stmt, x)
	if x.Type().Kind() == types.TFUNC {
		y, _ := callbackValue(v).(*ir.Name)
		if y == nil || y.Type().Kind() != types.TFUNC || !types.IdenticalStrict(x.Type().Underlying(), y.Type().Underlying()) {
			return nil
		}
		return y
	}
	y, _ := v.(*ir.Name)
	if y == nil || !types.Identical(y.Type(), x.Type()) {
		return nil
	}
	return y
}

// Follow a single acyclic path to nominate an origin. The solver must
// still prove that candidate on all incoming paths, including backedges.
func (flow *forwardFlow) predecessorTree(entry *flowPoint) map[*flowPoint]*flowPoint {
	parent := map[*flowPoint]*flowPoint{entry: nil}
	queue := []*flowPoint{entry}
	for i := 0; i < len(queue); i++ {
		p := queue[i]
		for _, v := range flow.next[p] {
			if _, seen := parent[v]; !seen {
				parent[v] = p
				queue = append(queue, v)
			}
		}
	}
	return parent
}

func (r *reachingValues) candidate(p *flowPoint, x *ir.Name, origin func(ir.Node, *ir.Name) *ir.Name) *ir.Name {
	for x != nil {
		p = r.parent[r.positions.before(p, x)]
		if p == nil {
			return nil
		}
		stmt := r.flow.stmt[p]
		if !writesIndex(stmt, x, nil) {
			continue
		}
		if root := origin(stmt, x); root != nil {
			return root
		}
		x = copiedName(stmt, x)
	}
	return nil
}

// solveForward joins facts from every incoming edge. The input to each
// point is private. Transfer and branch must leave their input untouched,
// including when two successors share the same output. A domain with
// unbounded ascending chains can widen at loop headers.
func solveForward[S any](r *reachingValues, initial S, transfer func(*flowPoint, S) S,
	branch func(S, *ir.BinaryExpr, bool) S, clone func(S) S, join func(S, S, bool) bool) map[*flowPoint]S {
	in := map[*flowPoint]S{r.entry: initial}
	work := []*flowPoint{r.entry}
	queued := make(map[*flowPoint]bool)
	for len(work) > 0 {
		p := work[0]
		work = work[1:]
		queued[p] = false
		out := transfer(p, in[p])
		next := r.flow.next[p]
		for j, q := range next {
			state := out
			if cmp, ok := r.flow.predicate[p].(*ir.BinaryExpr); ok && len(next) == 2 && next[0] != next[1] {
				state = branch(out, cmp, j == 0)
			}
			if old, ok := in[q]; !ok {
				in[q] = clone(state)
			} else if !join(old, state, r.flow.headers[q] != nil) {
				continue
			}
			if !queued[q] {
				work = append(work, q)
				queued[q] = true
			}
		}
	}
	return in
}
