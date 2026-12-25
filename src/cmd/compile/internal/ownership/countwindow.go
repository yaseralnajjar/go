// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A count result never exceeds the length of its input. It may be
// negative on failure. The error ABI adds one result during lowering.
func validCountParam(sig *types.Type, param, results int) bool {
	return param == 0 || sig.Recv() == nil && countInputType(sig, param, results)
}

// Positions in the summary always exclude the receiver. A method
// expression adds it back only when selecting the actual argument.
func countInputType(sig *types.Type, param, results int) bool {
	return param > 0 && param <= sig.NumParams() &&
		sig.NumResults() == results && sig.Result(0).Type == types.Types[types.TINT] && view(sig.Param(param-1).Type)
}

// callCount identifies the exact input header and reports whether
// the lower bound holds even on failure. Neither fact proves that
// the caller still has the same header at a later use.
func callCount(call *ir.CallExpr) (buf *ir.Name, nonnegative bool) {
	arg, nonnegative := countArgument(call)
	buf, _ = arg.(*ir.Name)
	return buf, nonnegative
}

func countArgument(call *ir.CallExpr) (ir.Node, bool) {
	if call == nil {
		return nil, false
	}
	fn := errorTarget(call)
	if fn == nil {
		return nil, false
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	i := fact.CountParam
	if fn.Type().Recv() != nil {
		if fact.BoundedRead && fact.CountAllLengths && len(call.Args) == 2 {
			return call.Args[1], true
		}
		if i == 0 {
			return nil, false
		}
		i++
	}
	if i <= 0 || i > len(call.Args) {
		return nil, false
	}
	return call.Args[i-1], fact.CountAllLengths
}

// A count may be forwarded directly or as two unchanged local names.
// Never pair a count from one operation with the status of another.
func countSource(fn *ir.Func, results ir.Nodes) (*ir.Name, bool) {
	if len(results) != 2 {
		return nil, false
	}
	if n, ok := results[0].(*ir.Name); ok {
		as, _ := n.Defn.(*ir.AssignListStmt)
		err, ok := results[1].(*ir.Name)
		if !ok || as == nil || !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || as.Lhs[0] != n || as.Lhs[1] != err ||
			err.Defn != as || !stableCountLocal(fn, n) || !stableCountLocal(fn, err) {
			return nil, false
		}
		results = as.Rhs
	}
	return callCount(errorTuple(results))
}

func stableCountLocal(fn *ir.Func, x *ir.Name) bool {
	return x.Class == ir.PAUTO && x.Curfn == fn && !x.IsClosureVar() && !ir.IsBlank(x) && !ir.Reassigned(x)
}

// Infer the same relationship on all returns before error tuples are
// split into their lower-level representation. A recursive group cannot
// certify its own results.
func inferCountParams(pkg *ir.Package, checked map[*ir.Func]bool) {
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			inferLengthResult(pkg, fn)
			progress := proveReadProgress(fn)
			sig := fn.Type()
			if !checked[fn] || !concreteDeclaration(fn) || sig.NumResults() != 2 || sig.Result(0).Type != types.Types[types.TINT] {
				continue
			}
			var returns []*ir.ReturnStmt
			if ir.Any(fn, func(n ir.Node) bool {
				if ret, ok := n.(*ir.ReturnStmt); ok {
					if progress == nil && len(ret.Results) != 2 || len(ret.Init()) != 0 {
						return true
					}
					returns = append(returns, ret)
				}
				// A direct defer cannot replace unnamed results. A
				// recovered exit returns zeroes, which satisfy the bound.
				return n.Op() == ir.OCLOSURE || n.Op() == ir.ODEFER && (sig.Result(0).Sym != nil || sig.Result(1).Sym != nil)
			}) || len(returns) == 0 {
				continue
			}
			var guards countGuards
		params:
			for i, param := range sig.Params() {
				p, _ := param.Nname.(*ir.Name)
				if p == nil || p.Class != ir.PPARAM || p.Curfn != fn || !view(param.Type) || !guards.inputBound(fn, p) {
					continue
				}
				// A progress loop also covers bare returns of its named
				// counter. Otherwise meet the proof from every return.
				all := true
				if progress != nil {
					if progress != p {
						continue
					}
				} else {
					var total *ir.Name
					for _, ret := range returns {
						if ret.Results[0] == total || resultCountBound(ret.Results[0], p) == countAnyLength || guards.prove(fn, ret, p) {
							continue
						}
						buf, nonnegative := countSource(fn, ret.Results)
						if buf != p {
							n, _ := ret.Results[0].(*ir.Name)
							if total != nil || !accumulatedCount(fn, p, n) {
								continue params
							}
							total = n
							continue
						}
						all = all && nonnegative
					}
				}
				fact := pkg.OwnershipSummaries[fn]
				fact.CountParam = i + 1
				fact.CountAllLengths = all
				saveSummary(pkg, fn, fact)
				break
			}
		}
	})
}

// accumulatedCount proves that total stays in [0, len(input)] as a loop
// consumes the input. With no pending step, total + len(p) is at most
// the entry length. Adding a count bounded by the current length cannot
// overflow. A return is safe immediately, but another addition must wait
// until precisely that count has been removed from the header.
func accumulatedCount(fn *ir.Func, p, total *ir.Name) bool {
	if total == nil || total.Class != ir.PAUTO || total.Curfn != fn || total.IsClosureVar() || total.Addrtaken() ||
		total.AutoTemp() || total.Type() != types.Types[types.TINT] || p.Addrtaken() || !ir.Reassigned(p) {
		return false
	}
	init, ok := total.Defn.(*ir.AssignStmt)
	if !ok || !init.Def || init.X != total || init.Y == nil || !integerLiteral(init.Y, 0) {
		return false
	}

	var values valueFlow
	r := values.graph(fn, nil)
	if r == nil || r.blocked[total] || r.blocked[p] {
		return false
	}
	r.indexCountWrites()
	r.parent = r.flow.predecessorTree(r.entry)
	var bounds []*valueProof
	valid := checkFlowStates(r.flow, r.entry, (*ir.Name)(nil), func(at *flowPoint, pending *ir.Name) (*ir.Name, bool) {
		stmt := r.flow.stmt[at]
		if stmt == init {
			return nil, true
		}
		if writesIndex(stmt, total, nil) {
			add, ok := stmt.(*ir.AssignOpStmt)
			if pending != nil || !ok || add.AsOp != ir.OADD || len(add.Init()) != 0 {
				return nil, false
			}
			n, ok := add.Y.(*ir.Name)
			if !ok || n == total || n.Type() != total.Type() || n.Curfn != fn || n.Addrtaken() || n.IsClosureVar() || r.blocked[n] {
				return nil, false
			}
			goal := valueGoal{header: p, nonnegative: true}
			bounds = append(bounds, r.require(r.need(at, n, goal)))
			return n, true
		}
		if writesIndex(stmt, p, nil) {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || len(as.Init()) != 0 || pending == nil {
				return nil, false
			}
			s, ok := as.Y.(*ir.SliceExpr)
			return nil, ok && suffixWindow(s, p) && s.Low == pending
		}
		return pending, pending == nil || !writesIndex(stmt, pending, nil)
	})
	if !valid || len(bounds) == 0 {
		return false
	}
	r.solve()
	return allProven(bounds)
}

// A count bounded by len(p) remains in bounds through a self-append,
// even if growth replaces the backing array. Restoring the same saved
// length also preserves the bound on a later loop iteration. A read
// count, unlike a length snapshot, can be negative until guarded.
func (f *forwardFlow) preservesLength(entry, use *flowPoint, def ir.Node, p, snapshot *ir.Name) bool {
	if use == entry || len(use.pred) == 0 {
		return false
	}
	seen := make(map[*flowPoint]bool)
	work := append([]*flowPoint(nil), use.pred...)
	for len(work) != 0 {
		at := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[at] || f.stmt[at] == def {
			continue
		}
		if at == entry {
			return false
		}
		if stmt := f.stmt[at]; overwritesHeader(stmt, nil, p) {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || !selfAppend(as, p) && (snapshot == nil || prefixTarget(as) != p || savedLength(p.Curfn, as) != snapshot) {
				return false
			}
		}
		seen[at] = true
		work = append(work, at.pred...)
	}
	return true
}

// Each result must still be bound to the exact temporaries from the
// checked call. The third result is the identity tag, empty on success.
type countBinding struct {
	def               ir.Node
	n, buf, tag       *ir.Name
	alwaysNonnegative bool
}

// When both endpoints are the same local count, a full slice
// has exactly the bounds obligations of the two-index slice.
// Each proof below must also establish the reaching definition.
func countWindowShape(s *ir.SliceExpr) bool {
	if len(s.Init()) != 0 {
		return false
	}
	if s.Op() == ir.OSLICE3 {
		high, ok := s.High.(*ir.Name)
		return ok && high == s.Max
	}
	return (s.Op() == ir.OSLICE || s.Op() == ir.OSLICESTR) && s.Max == nil
}

// For a[k:n] and a[n-k:n], the same inequality k <= n proves the
// lower endpoint is between zero and n. In the second form it also
// proves that the subtraction cannot overflow. Both reads of n must
// name the same int, with no intervening evaluation.
func countWindowMinimum(s *ir.SliceExpr) int64 {
	if s.High == nil {
		return 0
	}
	if sub, ok := s.Low.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && len(sub.Init()) == 0 {
		high, ok := s.High.(*ir.Name)
		if !ok || high != sub.X || high.Type() != types.Types[types.TINT] || len(sub.Y.Init()) != 0 {
			return -1
		}
		return bound(sub.Y, -1)
	}
	return bound(s.Low, 0)
}

func windowCount(fn *ir.Func, s *ir.SliceExpr) (countBinding, bool) {
	var b countBinding
	if !countWindowShape(s) || s.Op() == ir.OSLICESTR {
		return b, false
	}
	end := s.High
	if end == nil {
		end = s.Low
	} else if countWindowMinimum(s) < 0 {
		return b, false
	}
	buf, ok := s.X.(*ir.Name)
	if !ok {
		return b, false
	}
	b, ok = boundCountResult(fn, end, buf)
	return b, ok && b.buf == s.X
}

// A copy of the count can outlive the input header. Keep the identity
// of the original call and its status together. Only uses that access
// the input again need to check the current header.
func boundCountResult(fn *ir.Func, end ir.Node, header *ir.Name) (countBinding, bool) {
	var b countBinding
	n, ok := end.(*ir.Name)
	if !ok || n.Type() != types.Types[types.TINT] {
		return b, false
	}
	if as, ok := n.Defn.(*ir.AssignStmt); ok && as.Def && as.Op() == ir.OAS && as.X == n && stableCountLocal(fn, n) {
		if buf := copyBound(as.Y, header); buf != nil {
			if buf.Curfn != fn || buf.Addrtaken() || buf.IsClosureVar() || buf.Class != ir.PPARAM && buf.Class != ir.PAUTO || !view(buf.Type()) {
				return b, false
			}
			return countBinding{def: as, n: n, buf: buf, alwaysNonnegative: true}, true
		}
		call, ok := as.Y.(*ir.CallExpr)
		if !ok {
			return b, false
		}
		arg, fact := lengthArgument(call, typecheck.Target, 0)
		buf, _ := arg.(*ir.Name)
		if buf == nil || !buf.Type().IsSlice() || buf.Curfn != fn || buf.IsClosureVar() || buf.Addrtaken() ||
			buf.Class != ir.PPARAM && buf.Class != ir.PAUTO || ir.Reassigned(buf) {
			return b, false
		}
		return countBinding{def: as, n: n, buf: buf, alwaysNonnegative: fact.Nonnegative}, true
	}
	as, ok := n.Defn.(*ir.AssignListStmt)
	if !ok || !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) != 3 || len(as.Rhs) != 3 || as.Lhs[0] != n || !stableCountLocal(fn, n) {
		return b, false
	}
	inner := resultCallInit(as.Rhs[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
		return b, false
	}
	call, _ := inner.Rhs[0].(*ir.CallExpr)
	buf, nonnegative := callCount(call)
	if buf == nil || buf.Curfn != fn || buf.IsClosureVar() || buf.Addrtaken() ||
		buf.Class != ir.PPARAM && buf.Class != ir.PAUTO ||
		!verifiedResultTemps(fn, call.Fun.Type(), inner, as.Rhs) {
		return b, false
	}
	tag, _ := as.Lhs[2].(*ir.Name)
	if tag != nil && (tag.Defn != as || !stableCountLocal(fn, tag)) {
		tag = nil
	}
	return countBinding{as, n, buf, tag, nonnegative}, true
}

func (b countBinding) inBounds(f *forwardFlow, entry, at *flowPoint) bool {
	return b.alwaysNonnegative || f.provesGuard(entry, at, b.n, b.nonnegative)
}

// A successful status test and a nonnegative count test may establish
// the same fact on different incoming edges.
func (b countBinding) nonnegative(test *ir.BinaryExpr, yes bool) bool {
	if b.tag != nil && test.X == b.tag && (test.Op() == ir.OEQ || test.Op() == ir.ONE) &&
		ir.IsConst(test.Y, constant.String) && ir.StringVal(test.Y) == "" {
		return yes == (test.Op() == ir.OEQ)
	}
	return nonnegativeCount(test, yes, b.n)
}

// A branch can discharge the lower bound independently on each path.
// The upper bound must still reach the same input header. A comparison
// on a source before a copy can also constrain the copied value.
func (f *forwardFlow) countEdge(from, to *flowPoint, x *ir.Name, minimum int64) bool {
	test, ok := f.predicate[from].(*ir.BinaryExpr)
	next := f.next[from]
	return ok && len(next) == 2 && next[0] != next[1] && countLowerBound(test, next[0] == to, x, minimum)
}

func nonnegativeCount(test *ir.BinaryExpr, yes bool, n *ir.Name) bool {
	return countLowerBound(test, yes, n, 0)
}

// Normalize strict comparisons without adding one to a possibly
// maximal constant. All requested minima are nonnegative.
func countLowerBound(test *ir.BinaryExpr, yes bool, n *ir.Name, minimum int64) bool {
	x, op, k := limitOperands(test)
	if x != n || k < 0 || minimum < 0 {
		return false
	}
	if yes {
		return op == ir.OGT && k >= minimum-1 || (op == ir.OGE || op == ir.OEQ) && k >= minimum
	}
	return op == ir.OLE && k >= minimum-1 || (op == ir.OLT || op == ir.ONE) && k >= minimum
}

// The status establishes nonnegativity. A window starting at a positive
// offset needs a second proof on every incoming path. Keep this query
// separate from the cache of nonnegative count proofs.
func (b countBinding) covers(f *forwardFlow, entry, at *flowPoint, s *ir.SliceExpr) bool {
	if !b.inBounds(f, entry, at) {
		return false
	}
	low := countWindowMinimum(s)
	if low == 0 {
		return true
	}
	return f.checkGuard(entry, at, b.n, false, func(test *ir.BinaryExpr, yes bool) bool {
		if low == 1 {
			x, op, k := limitOperands(test)
			if x == b.n && k == 0 && (yes && op == ir.ONE || !yes && op == ir.OEQ) {
				return true
			}
		}
		return countLowerBound(test, yes, b.n, low)
	})
}

// Prefixes and suffixes require the same proof. Reconstruct it from
// checked tuples so it can be repeated after statement lowering.
func countWindows(fn *ir.Func) map[*ir.SliceExpr]bool {
	var windows map[*ir.SliceExpr]countBinding
	ir.Visit(fn, func(node ir.Node) {
		if s, ok := node.(*ir.SliceExpr); ok {
			if b, ok := windowCount(fn, s); ok {
				if windows == nil {
					windows = make(map[*ir.SliceExpr]countBinding)
				}
				windows[s] = b
			}
		}
	})
	if len(windows) == 0 || ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE || n.Op() == ir.OGOTO }) {
		return nil
	}
	// A local header can change after the window is evaluated, even
	// in the very assignment that contains it. Match the generation
	// read by the call on every incoming path. Hidden writes without
	// an independent evaluation point invalidate the proof.
	events := make(map[ir.Node]*flowPoint, len(windows))
	for s := range windows {
		events[s] = nil
	}
	var values valueFlow
	r := values.graph(fn, events)
	if r == nil {
		return nil
	}
	valid := make(map[*ir.SliceExpr]bool)
	for s, b := range windows {
		at := events[s]
		if at != nil && !r.blocked[b.buf] && r.flow.preservesLength(r.entry, at, b.def, b.buf, nil) && b.covers(r.flow, r.entry, at, s) {
			valid[s] = true
		}
	}
	return valid
}

// A checked count can size an allocation of elements no wider than
// the input elements. This follows from the allocation byte limit at
// the call, even if the header has since been reassigned. A negative
// failure result still needs to be excluded on every incoming edge.
func allocationCount(fn *ir.Func, m *ir.MakeExpr) (countBinding, bool) {
	n, k := variableSlice(m)
	if n == nil || n != k && !integerLiteral(n, 0) {
		return countBinding{}, false
	}
	b, ok := boundCountResult(fn, k, nil)
	return b, ok && b.buf.Type().Elem().Size() >= m.Type().Elem().Size()
}

// Record an obligation only when the normal bounds and unwind paths
// are unavailable. The assignment must survive until the final check.
func (c *checker) requireCountSize(as *ir.AssignStmt, m *ir.MakeExpr) bool {
	if _, ok := allocationCount(c.fn, m); !ok && !rangeCountSize(c.fn, as, m) {
		if size, _ := rowAccumulator(c.fn, m); size == nil || !c.hasRowStorage() {
			return false
		}
	}
	c.countSizes = append(c.countSizes, as)
	return true
}

func (c *checker) verifyCountSizes() {
	g := newForwardGraph()
	f := g.forward
	f.events = make(map[ir.Node]*flowPoint, len(c.countSizes))
	for _, as := range c.countSizes {
		f.events[as] = nil
	}
	entry := g.list(c.fn.Body, new(flowPoint), flowTargets{})
	for _, as := range c.countSizes {
		at := f.events[as]
		m := assignedMake(as)
		if call, ok := as.Y.(*ir.CallExpr); ok && as.Def {
			m = typecheck.Target.OwnershipSliceMakes[call]
		}
		b, ok := allocationCount(c.fn, m)
		if g.valid && at != nil && f.stmt[at] == as {
			if ok && b.inBounds(f, entry, at) || rangeCountSize(c.fn, as, m) || c.rowCountSize(f, entry, at, m) {
				continue
			}
		}
		reject(as, "allocation requires a nonnegative, bounded count on every path")
		return
	}
}
