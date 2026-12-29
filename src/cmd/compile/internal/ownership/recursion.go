// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"internal/abi/ownershipabi"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// An acyclic function has no entry. For each recursive component, keep
// its leading measure only after proving descent on all remaining cycles.
// A nil parameter marks an unproved cycle and cannot authorize stack growth.
type recursionPlan map[*ir.Func]recursionMeasure

// A measure is an immutable integer parameter or the length of an
// immutable header. The lower bound belongs to a particular call edge.
type recursionMeasure struct {
	param  *ir.Name
	index  int
	least  uint64
	frames uint64 // maximum live activations, zero if no useful bound
}

func recursiveEntries(funcs []*ir.Func) recursionPlan {
	var guarded recursionPlan
	idx := recursionIndex{funcs: funcs}
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if !recursive {
			return
		}
		if guarded == nil {
			guarded = make(recursionPlan)
		}
		rank := idx.descends(group)
		for _, fn := range group {
			guarded[fn] = rank[fn]
		}
	})
	return guarded
}

// Collect all internal calls before trying any measure. Every call must
// have a unique evaluation point, including calls in tests and initializers.
type recursiveBody struct {
	graph  *reachingValues
	params []recursionMeasure
	bounds map[recursionInput]map[*flowPoint]recursionBound
}

func (idx *recursionIndex) descends(group []*ir.Func) recursionPlan {
	bodies := make(map[*ir.Func]*recursiveBody, len(group))
	calls := make(recursiveCalls)
	for _, fn := range group {
		if !concreteBody(fn) && !recoveryShape(fn) {
			return nil
		}
		bodies[fn] = new(recursiveBody)
	}
	for _, fn := range group {
		body := bodies[fn]
		events := make(map[ir.Node]*flowPoint)
		if ir.Any(fn, func(n ir.Node) bool {
			dst := directTarget(n)
			if bodies[dst] == nil {
				return false
			}
			call := n.(*ir.CallExpr)
			if call.GoDefer || len(call.Init()) != 0 {
				return true
			}
			events[call] = nil
			calls[dst] = append(calls[dst], recursionSite{fn, call})
			return false
		}) || len(events) == 0 {
			return nil
		}
		r := new(valueFlow).graph(fn, events)
		if r == nil {
			return nil
		}
		body.graph = r
		writes := indexOracle(fn)
		for i, field := range fn.Type().Params() {
			x, _ := field.Nname.(*ir.Name)
			t := field.Type
			if x == nil || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() ||
				!t.IsInteger() && !t.IsString() && !t.IsSlice() || r.blocked[x] || writes().Reassigned(x) {
				continue
			}
			body.params = append(body.params, recursionMeasure{param: x, index: i})
		}
		if len(body.params) == 0 {
			return nil
		}
	}
	return idx.rank(bodies, group, calls)
}

// A measure that never increases rules out an infinite chain containing
// infinitely many strict steps. The tail of any remaining chain must lie
// in a cycle of level calls. Each such component may use a different next
// measure. Earlier strict steps can reset any of those later measures.
//
// No backtracking is needed. Each successful round removes at least one
// call and preserves every proof available for the remaining cycles.
func (idx *recursionIndex) rank(bodies map[*ir.Func]*recursiveBody, group []*ir.Func, calls recursiveCalls) recursionPlan {
	for _, first := range bodies[group[0]].params {
		chosen := recursionPlan{group[0]: first}
		level := idx.checkCycle(bodies, group, calls, chosen)
		if level == nil {
			continue
		}
		for _, part := range level.cycles(group) {
			inner := idx.rank(bodies, part, level.internal(part))
			if inner == nil {
				return nil
			}
			// Each strict step may reset the entire inner rank. Within
			// one level run we enter each component at most once, since
			// the graph of components is acyclic.
			for _, fn := range part {
				m := chosen[fn]
				m.frames = frameProduct(m.frames, inner[fn].frames)
				chosen[fn] = m
			}
		}
		return chosen
	}
	return nil
}

// Larger products cannot improve the reservation even at one byte per
// frame. Zero propagates an unknown bound through the remaining ranks.
func frameProduct(a, b uint64) uint64 {
	if b == 0 || a > ownershipabi.MaxStackGrowth/b {
		return 0
	}
	return a * b
}

// Once a callee parameter is chosen, its argument at each incoming call
// determines the caller's parameter. All paths back to the same function
// must agree. This permits different parameter positions and unrelated
// guards without searching the product of all the parameter lists.
func (idx *recursionIndex) checkCycle(bodies map[*ir.Func]*recursiveBody, group []*ir.Func, calls recursiveCalls, chosen recursionPlan) recursiveCalls {
	work := []*ir.Func{group[0]}
	level := make(recursiveCalls)
	strict := false
	halving := true
	relays := make(map[*ir.Func][]*ir.Func)
	var required []*ir.Func
	for len(work) != 0 {
		dst := work[len(work)-1]
		work = work[:len(work)-1]
		for _, site := range calls[dst] {
			fn, call := site.caller, site.call
			body := bodies[fn]
			i := chosen[dst].index
			if len(call.Args) <= i {
				return nil
			}
			r := body.graph
			at := r.flow.events[call]
			if at == nil {
				return nil
			}
			m, assigned := chosen[fn]
			candidates := body.params
			if assigned {
				candidates = []recursionMeasure{m}
			}
			m, change, needsSign := idx.edgeMeasure(body, at, call.Args[i], candidates)
			if needsSign {
				required = append(required, fn)
			}
			switch change {
			case unknownChange:
				return nil
			case decreasing:
				strict = true
				halving = halving && idx.halves(fn, m, call.Args[i])
			case nonincreasing:
				level[dst] = append(level[dst], site)
				if m.param.Type().IsInteger() && m.param.Type().IsSigned() && !r.flow.checkGuard(r.entry, at, m.param, false, func(test *ir.BinaryExpr, yes bool) bool {
					return nonnegativeCount(test, yes, m.param)
				}) {
					relays[dst] = append(relays[dst], fn)
				}
			}
			if !assigned {
				chosen[fn] = m
				work = append(work, fn)
			}
		}
	}
	if len(chosen) != len(group) || !strict {
		return nil
	}
	// A strictly decreasing edge always supplies a nonnegative value.
	// An unchanged argument can instead carry a negative value through
	// any number of wrappers. Propagate the precondition back to all
	// such entries, stopping only at an independently checked guard.
	seen := make(map[*ir.Func]bool)
	for len(required) > 0 {
		fn := required[len(required)-1]
		required = required[:len(required)-1]
		if seen[fn] {
			continue
		}
		seen[fn] = true
		// A reset can come from the same caller, even the same function.
		// Only these exact sites have already been checked. A shared
		// generic body must hold for callers in other packages too.
		if fn.Type().HasShape() || !idx.nonnegative(fn, chosen[fn].index, func(site recursionSite) bool {
			return slices.Contains(calls[fn], site)
		}) {
			return nil
		}
		required = append(required, relays[fn]...)
	}
	// Level calls preserve the measure's type. Count the possible
	// runs between strict steps, including the final run at zero.
	for fn, m := range chosen {
		t := m.param.Type()
		if !t.IsInteger() {
			t = types.Types[types.TINT] // length
		}
		width := uint64(t.Size() * 8)
		if halving {
			m.frames = width + 1
		} else {
			m.frames = frameProduct(1, uint64(1)<<width)
		}
		chosen[fn] = m
	}
	return level
}

// Only called on a proved strict edge. smaller has checked every
// arithmetic step, including its constant operand and nonnegative
// input. A final division or shift therefore removes at least one bit.
// For a prefix the upper endpoint bounds the length of the result.
func (idx *recursionIndex) halves(fn *ir.Func, m recursionMeasure, arg ir.Node) bool {
	x := idx.operand(fn, arg)
	if !m.param.Type().IsInteger() {
		s, ok := x.(*ir.SliceExpr)
		if !ok || s.High == nil || idx.operand(fn, s.X) != m.param {
			return false
		}
		x = idx.operand(fn, s.High)
		if !idx.smaller(fn, m, x, 0) {
			return false
		}
	}
	return x.Op() == ir.ODIV || x.Op() == ir.ORSH
}

// All supported steps have a single input parameter. Try the normal
// proof first so a stronger guard never acquires an entry precondition.
func (idx *recursionIndex) edgeMeasure(body *recursiveBody, at *flowPoint, arg ir.Node, candidates []recursionMeasure) (recursionMeasure, measureChange, bool) {
	for _, m := range candidates {
		t := m.param.Type()
		if t != arg.Type() {
			continue
		}
		if change := idx.guardedChange(body, m, at, arg, false); change != unknownChange {
			return m, change, false
		}
		if t.IsInteger() && t.IsSigned() {
			if change := idx.guardedChange(body, m, at, arg, true); change != unknownChange {
				return m, change, true
			}
		}
	}
	return recursionMeasure{}, unknownChange, false
}

// A signed entry assumption must never leak into an unconditional proof.
type recursionInput struct {
	param       *ir.Name
	nonnegative bool
}

type recursionBound struct {
	least    uint64
	negative bool // negative values are still possible
}

func (idx *recursionIndex) guardedChange(body *recursiveBody, m recursionMeasure, at *flowPoint, arg ir.Node, nonnegative bool) measureChange {
	r := body.graph
	if idx.operand(r.fn, arg) == m.param {
		return nonincreasing
	}
	key := recursionInput{m.param, nonnegative}
	if body.bounds == nil {
		body.bounds = make(map[recursionInput]map[*flowPoint]recursionBound)
	}
	if body.bounds[key] == nil {
		body.bounds[key] = idx.lowerBounds(r, key)
	}
	m.least = body.bounds[key][at].least
	change := idx.change(r.fn, m, arg)
	if m.least == 0 && change == decreasing {
		// A successful suffix projection cannot grow the slice, but
		// without a positive floor it might preserve an empty slice.
		return nonincreasing
	}
	return change
}

// Propagate the lower bound of one immutable parameter (or its length).
// Excluding the current minimum advances it. A join, including a loop
// backedge, keeps the weakest incoming bound. After the first visit a
// point can only weaken, and all bounds come from the finite set of
// comparisons and their immediate successors.
func (idx *recursionIndex) lowerBounds(r *reachingValues, key recursionInput) map[*flowPoint]recursionBound {
	t := key.param.Type()
	entry := recursionBound{negative: t.IsInteger() && t.IsSigned() && !key.nonnegative}
	in := map[*flowPoint]recursionBound{r.entry: entry}
	work := []*flowPoint{r.entry}
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		next := r.flow.next[p]
		test, _ := r.flow.predicate[p].(*ir.BinaryExpr)
		for i, q := range next {
			b := in[p]
			if test != nil && len(next) == 2 && next[0] != next[1] {
				b = idx.guardFloor(r.fn, key.param, test, i == 0, b)
			}
			if old, ok := in[q]; ok && (old.negative || !b.negative && old.least <= b.least) {
				continue
			}
			in[q] = b
			work = append(work, q)
		}
	}
	return in
}

// Build once per pass. Reductions replace recursive calls with loops,
// so the stack analysis indexes the resulting bodies independently.
type recursionIndex struct {
	funcs  []*ir.Func
	sites  map[*ir.Func][]recursionSite
	writes map[*ir.Func]*ir.ReassignOracle
}

type recursionSite struct {
	caller *ir.Func
	call   *ir.CallExpr // nil for a reference other than a direct call
}

// Index references once, and only if a component needs a proof at its
// callers. An indirect use makes the entry argument unknown.
func recursionSites(funcs []*ir.Func) map[*ir.Func][]recursionSite {
	sites := make(map[*ir.Func][]recursionSite)
	for _, caller := range funcs {
		var visit func(ir.Node, ir.Node)
		visit = func(n, parent ir.Node) {
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && x.Func != nil && x.Sym().Pkg == types.LocalPkg {
				site := recursionSite{caller: caller}
				if call, ok := parent.(*ir.CallExpr); ok && directTarget(call) == x.Func && call.Fun == x && !call.GoDefer && !slices.Contains(call.Args, n) {
					site.call = call
				}
				sites[x.Func] = append(sites[x.Func], site)
				return
			}
			ir.DoChildrenWithHidden(n, func(child ir.Node) bool { visit(child, n); return false })
		}
		for _, stmt := range caller.Body {
			visit(stmt, caller)
		}
	}
	return sites
}

// Only the main package has no future importers. Internal edges have
// a separate proof of descent. Check every other argument at its use.
func (idx *recursionIndex) nonnegative(fn *ir.Func, index int, internal func(recursionSite) bool) bool {
	if types.LocalPkg.Name != "main" || fn.Sym().Pkg != types.LocalPkg || !privateHelper(fn) || fn.Type().Recv() != nil {
		return false
	}
	if idx.sites == nil {
		idx.sites = recursionSites(idx.funcs)
	}
	for _, site := range idx.sites[fn] {
		if site.call == nil || len(site.call.Args) <= index {
			return false
		}
		if internal(site) {
			continue
		}
		arg := site.call.Args[index]
		if arg.Type() != fn.Type().Param(index).Type || !idx.nonnegativeArgument(site.caller, arg) {
			return false
		}
	}
	return len(idx.sites[fn]) != 0
}

// operand follows immutable copies without stripping conversions.
// A narrower length or a change of signedness can change the measure.
// Stop at any unproved name. The declaration count bounds the walk
// even if a malformed definition refers back to itself.
func (idx *recursionIndex) operand(fn *ir.Func, v ir.Node) ir.Node {
	if fn == nil {
		return v
	}
	for range fn.Dcl {
		x, ok := v.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() {
			return v
		}
		def, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != x || def.Y == nil || def.Y.Type() != x.Type() {
			return v
		}
		if idx.writes == nil {
			idx.writes = make(map[*ir.Func]*ir.ReassignOracle)
		}
		if idx.writes[fn] == nil {
			var writes ir.ReassignOracle
			writes.Init(fn)
			idx.writes[fn] = &writes
		}
		if idx.writes[fn].Reassigned(x) {
			return v
		}
		v = def.Y
	}
	return v
}

func (idx *recursionIndex) nonnegativeArgument(caller *ir.Func, v ir.Node) bool {
	v = idx.operand(caller, v)
	switch v.Op() {
	case ir.OLEN, ir.OCAP:
		return true
	case ir.OAND:
		mask := v.(*ir.BinaryExpr)
		_, left := recursionConstant(mask.X)
		_, right := recursionConstant(mask.Y)
		return left || right
	case ir.OCONV:
		src := v.(*ir.ConvExpr).X.Type()
		return src.IsInteger() && !src.IsSigned() && src.Size() < v.Type().Size()
	}
	_, ok := recursionConstant(v)
	return ok
}

func recursionConstant(n ir.Node) (uint64, bool) {
	if len(n.Init()) != 0 || !ir.IsConst(n, constant.Int) {
		return 0, false
	}
	return constant.Uint64Val(n.Val())
}

// Normalize to the false edge of a test against a nonnegative constant.
// A signed input can become nonnegative here or arrive with a
// separately discharged precondition on entries to the component.
func (idx *recursionIndex) guardFloor(fn *ir.Func, param *ir.Name, test *ir.BinaryExpr, yes bool, in recursionBound) recursionBound {
	x, y, op := idx.operand(fn, test.X), idx.operand(fn, test.Y), test.Op()
	k, ok := recursionConstant(y)
	if !ok {
		k, ok = recursionConstant(x)
		if !ok {
			return in
		}
		x, op = y, commuteComparison(op)
	}
	integer := param.Type().IsInteger()
	if integer && x != param || !integer && !currentLength(x, param) {
		return in
	}
	if yes {
		switch op {
		case ir.OGT:
			op = ir.OLE
		case ir.OGE:
			op = ir.OLT
		case ir.OEQ:
			op = ir.ONE
		case ir.ONE:
			op = ir.OEQ
		default:
			return in
		}
	}
	return in.refine(op, k)
}

// The false edge of n == k rules out just one value. That gives a
// stronger bound only when all smaller values have already been ruled out.
func (in recursionBound) refine(op ir.Op, k uint64) recursionBound {
	switch op {
	case ir.ONE, ir.OLT: // n == k or n >= k
		return recursionBound{least: max(in.least, k)}
	case ir.OLE: // n > k
		if k+1 != 0 {
			return recursionBound{least: max(in.least, k+1)}
		}
	case ir.OEQ:
		if !in.negative && in.least == k && k+1 != 0 {
			return recursionBound{least: k + 1}
		}
	}
	return in
}

// stepInput computes the least input for which x op k is at least
// need. Work from the outside in: (n/2)-1 needs n/2 >= 1 and thus
// n >= 2. Check against the guard before doing any arithmetic, so
// neither a large divisor nor a wide shift can wrap the proof.
func stepInput(op ir.Op, k, need, least uint64) (uint64, bool) {
	if least == 0 || need > least || k == 0 {
		return 0, false
	}
	switch op {
	case ir.OSUB:
		if k <= least-need {
			return need + k, true
		}
	case ir.ODIV:
		if k > 1 && need <= least/k {
			return need * k, true
		}
	case ir.ORSH:
		if need <= least>>k {
			return need << k, true
		}
	}
	return 0, false
}

type measureChange uint8

const (
	unknownChange measureChange = iota
	nonincreasing
	decreasing
)

// Compare the argument with the caller's measure on a successful
// call. Bounds, loans and exceptional exits are checked separately.
func (idx *recursionIndex) change(fn *ir.Func, m recursionMeasure, arg ir.Node) measureChange {
	arg = idx.operand(fn, arg)
	if arg == m.param {
		return nonincreasing
	}
	if m.param.Type().IsInteger() {
		if idx.smaller(fn, m, arg, 0) {
			return decreasing
		}
		return unknownChange
	}

	// Walk backwards through projections. A suffix cannot grow, even
	// when its low endpoint is dynamic. An explicit high endpoint can
	// expose spare capacity, so require a proof against length.
	result := nonincreasing
	seen := make(map[*ir.SliceExpr]bool)
	for arg != m.param {
		s, ok := arg.(*ir.SliceExpr)
		if !ok || seen[s] || len(s.Init()) != 0 || s.Op() != ir.OSLICE && s.Op() != ir.OSLICE3 && s.Op() != ir.OSLICESTR {
			return unknownChange
		}
		seen[s] = true
		arg = idx.operand(fn, s.X)
		if s.High != nil {
			hi := idx.operand(fn, s.High)
			src, _ := s.X.(*ir.Name)
			if src == nil || !currentLength(hi, src) {
				if arg != m.param {
					return unknownChange
				}
				if k, ok := recursionConstant(hi); ok && k < m.least || idx.smaller(fn, m, hi, 0) {
					return decreasing
				}
				return unknownChange
			}
		}
		if s.Low != nil {
			lo := idx.operand(fn, s.Low)
			if k, ok := recursionConstant(lo); ok && k > 0 || currentLength(lo, m.param) || idx.smaller(fn, m, lo, 1) {
				result = decreasing
			}
		}
	}
	return result
}

// Every accepted operation strictly decreases a positive input and
// cannot increase zero. Starting at the measured parameter, the first
// operation therefore makes progress even if a later one receives zero.
// For a sequence the starting value is len(param). A lower endpoint
// must also leave a positive amount to remove.
func (idx *recursionIndex) smaller(fn *ir.Func, m recursionMeasure, arg ir.Node, need uint64) bool {
	typ := m.param.Type()
	integer := typ.IsInteger()
	if !integer {
		typ = types.Types[types.TINT]
	}
	x := idx.operand(fn, arg)
	// Only a jump to a local definition can leave the expression tree.
	// Bound these jumps even for malformed cyclic definitions.
	for jumps := 0; jumps <= len(fn.Dcl); {
		step, ok := x.(*ir.BinaryExpr)
		if !ok || len(step.Init()) != 0 || step.Type() != typ {
			return false
		}
		k, ok := recursionConstant(idx.operand(fn, step.Y))
		if !ok {
			return false
		}
		need, ok = stepInput(step.Op(), k, need, m.least)
		if !ok {
			return false
		}
		x = idx.operand(fn, step.X)
		if integer && x == m.param || !integer && currentLength(x, m.param) {
			return true
		}
		if x != step.X {
			jumps++
		}
	}
	return false
}

// The caller already reserved room for the current activation. A base
// case that returns immediately needs no space for a successor. Inspect
// the final IR so cleanup, result conversions and hidden calls cannot
// run ahead of the first stack check. Keep the entry check for every
// form other than returning constants and unmodified scalar arguments.
func skipLeafCheck(fn *ir.Func) bool {
	if len(fn.Body) < 2 {
		return false
	}
	first, ok := fn.Body[0].(*ir.IfStmt)
	if !ok || len(first.Init()) != 0 || len(first.Body) != 1 || len(first.Else) != 0 {
		return false
	}
	test, ok := first.Cond.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 {
		return false
	}
	x, ok := test.X.(*ir.Name)
	if !ok || x.Class != ir.PPARAM || x.Curfn != fn || !x.Type().IsInteger() || !ir.IsConst(test.Y, constant.Int) || len(test.Y.Init()) != 0 {
		return false
	}
	ret, ok := first.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != fn.Type().NumResults() {
		return false
	}
	for _, x := range ret.Results {
		if len(x.Init()) != 0 || !scalar(x.Type()) {
			return false
		}
		if x.Op() != ir.OLITERAL {
			p, ok := x.(*ir.Name)
			if !ok || p.Class != ir.PPARAM || p.Curfn != fn {
				return false
			}
		}
	}
	// Linear descent saves just one check over the entire chain. Keep
	// its original spill placement. Branching descent can avoid a check
	// on every leaf, a substantial fraction of all activations.
	calls := 0
	return ir.Any(fn, func(n ir.Node) bool {
		if directTarget(n) == fn {
			calls++
		}
		return calls >= 2
	})
}

// The linker measures one activation with recursive edges cut and
// requires the check to precede all calls, including recursive calls.
func guardRecursion(fn *ir.Func) {
	ir.WithFunc(fn, func() {
		check := typecheck.Call(fn.Pos(), typecheck.LookupRuntime("ownershipStackCheck"), nil, false)
		at := 0
		if skipLeafCheck(fn) {
			at = 1
		}
		fn.Body = slices.Insert(fn.Body, at, check)
	})
	fn.Pragma |= ir.Noinline
}
