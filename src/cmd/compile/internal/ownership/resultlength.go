// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Each nonzero entry describes one independent result on every return.
func validSliceResults(sig *types.Type, fact ir.OwnershipSummary) bool {
	if fact.Result != ownedSliceResult || fact.Unwinds || fact.ErrorResult || fact.Length != nil ||
		len(fact.SliceResults) != sig.NumResults() {
		return false
	}
	found := false
	for j, result := range fact.SliceResults {
		if result == (ir.OwnershipSliceResult{}) {
			continue
		}
		if !fixedSlice(sig.Result(j).Type) {
			return false
		}
		if source := result.LengthParam; source != 0 {
			if source < 1 || source > sig.NumParams() {
				return false
			}
			t := sig.Param(source - 1).Type
			if !view(t) && !t.IsString() {
				return false
			}
		}
		found = true
	}
	return found
}

func resultLengthSource(pkg *ir.Package, call *ir.CallExpr, result int) *ir.Name {
	fn := directTarget(call)
	if fn == nil || call.IsDDD || call.GoDefer || len(call.Init()) != 0 || len(call.Args) != fn.Type().NumParams() {
		return nil
	}
	sources := pkg.OwnershipSummaries[fn].SliceResults
	if result < 0 || result >= len(sources) || sources[result].LengthParam <= 0 || sources[result].LengthParam > len(call.Args) {
		return nil
	}
	x, _ := call.Args[sources[result].LengthParam-1].(*ir.Name)
	return x
}

// The count is either an integer or the header whose length is used.
// A zero-length make with a requested capacity has no such dependency.
func makeCount(m *ir.MakeExpr) *ir.Name {
	if n, _ := variableSlice(m); n != nil {
		x, _ := n.(*ir.Name)
		return x
	}
	if m != nil && m.Cap == nil {
		return sizedSource(m)
	}
	return nil
}

func sliceCountSource(n ir.Node, x *ir.Name) *ir.Name {
	for i, src := range frameSources(n) {
		if src.owner == x {
			switch v := src.value.(type) {
			case *ir.MakeExpr:
				return makeCount(v)
			case *ir.CallExpr:
				return resultLengthSource(typecheck.Target, v, i)
			}
		}
	}
	return nil
}

func (r *reachingValues) indexAllocations() {
	r.positions = r.flow.writePositions(r.entry, func(x *ir.Name) bool {
		t := x.Type()
		return t != nil && (t.IsInteger() || t.IsSlice() || t.IsString())
	})
}

// Every forwarding edge must refer to an already proved group.
// Failure propagation changes the shape of the result tuple.
func inferSliceResults(pkg *ir.Package, checked []*ir.Func, signals unwindPlan) {
	ir.VisitFuncsBottomUp(checked, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			fact := pkg.OwnershipSummaries[fn]
			if fact.Result != ownedSliceResult || fact.Unwinds || fact.ErrorResult || signals[fn] != nil || pkg.OwnershipCancel[fn] {
				continue
			}
			if results := sliceResultFacts(fn); results != nil {
				fact.SliceResults = results
				saveSummary(pkg, fn, fact)
			}
		}
	})
}

func sliceResultFacts(fn *ir.Func) []ir.OwnershipSliceResult {
	returns, r := lengthReturns(fn)
	if r == nil || len(returns[0].Results) == 0 {
		return nil
	}
	if fn.Type().NumParams() != 0 {
		r.indexAllocations()
		r.parent = r.flow.predecessorTree(r.entry)
	}
	writes := indexOracle(fn)
	var results []ir.OwnershipSliceResult
	for j, field := range fn.Type().Results() {
		if !field.Type.IsSlice() {
			continue
		}
		result := ir.OwnershipSliceResult{ExplicitCap: true}
		for _, ret := range returns {
			if len(ret.Results) == 0 || !explicitCapacity(fn, ret.Results[j], writes) {
				result.ExplicitCap = false
				break
			}
		}
		if fn.Type().NumParams() != 0 {
			result.LengthParam = r.resultLengthParam(fn, returns, j, writes)
		}
		if result != (ir.OwnershipSliceResult{}) {
			if results == nil {
				results = make([]ir.OwnershipSliceResult, fn.Type().NumResults())
			}
			results[j] = result
		}
	}
	return results
}

// Follow one path to nominate a parameter, then check every
// reaching definition of every return.
func (r *reachingValues) resultLengthParam(fn *ir.Func, returns []*ir.ReturnStmt, j int, writes func() *ir.ReassignOracle) int {
	x, ok := returns[0].Results[j].(*ir.Name)
	if !ok {
		return 0
	}
	p := r.candidate(r.flow.events[returns[0]], x, sliceCountSource)
	if p == nil || p.Curfn != fn || p.Class != ir.PPARAM || p.Addrtaken() || p.IsClosureVar() ||
		!view(p.Type()) && !p.Type().IsString() || r.blocked[p] || writes().Reassigned(p) ||
		!r.provesResult(returns, j, valueGoal{allocation: p}) {
		return 0
	}
	for i, param := range fn.Type().Params() {
		if param.Nname == p {
			return i + 1
		}
	}
	return 0
}

// Full slice bounds fix capacity to max-low. The existing capacity
// analysis checks the bounds themselves, including any cap reads and
// the possibility of reaching into spare storage. Follow only stable
// headers to that boundary or an independently verified result.
func explicitCapacity(fn *ir.Func, v ir.Node, writes func() *ir.ReassignOracle) bool {
	return knownCapacity(fn, v, writes, nil)
}

// A message can also preserve the exact capacity of a local make.
// Follow all intermediate copies and projections, including temporary
// operands. The return audit runs after make lowering and relies only
// on full slices and checked result summaries.
func knownCapacity(fn *ir.Func, v ir.Node, writes func() *ir.ReassignOracle, messages *messageCaps) bool {
	if nilSlice(v) {
		return true
	}
	x, _ := v.(*ir.Name)
	var seen ir.NameSet
	for x != nil && x.Curfn == fn && x.Class == ir.PAUTO && !x.Addrtaken() && !x.IsClosureVar() && !writes().Reassigned(x) && !seen.Has(x) {
		seen.Add(x)
		if as, ok := x.Defn.(*ir.AssignStmt); ok && as.X == x && as.Def {
			if messages != nil && !messages.private[x] && as.Y != nil && as.Y.Op() == ir.OMAKESLICE {
				return true
			}
			if s, ok := as.Y.(*ir.SliceExpr); ok && s.Op() == ir.OSLICE3 && s.Max != nil && sliceProjection(s) != nil {
				return true
			}
		}
		if parent := sliceHeaderSource(x); parent != nil {
			x = parent
			continue
		}
		result := frameResult(x.Defn, x)
		return explicitResultCap(result.Call, result.Index)
	}
	return false
}

func explicitResultCap(call *ir.CallExpr, i int) bool {
	if call == nil || !ownedSliceCall(call) {
		return false
	}
	results := typecheck.Target.OwnershipSummaries[directTarget(call)].SliceResults
	return i >= 0 && i < len(results) && results[i].ExplicitCap
}

// Rebuild each published relationship after lowering, including the
// actual header passed to the runtime on each successful transfer.
func verifySliceResults(pkg *ir.Package, fn *ir.Func, fact ir.OwnershipSummary) bool {
	if !validSliceResults(fn.Type(), fact) {
		return false
	}
	returns, r := lengthReturns(fn)
	if r == nil {
		return false
	}
	writes := indexOracle(fn)
	var work []allocationDemand
	for j, result := range fact.SliceResults {
		if result == (ir.OwnershipSliceResult{}) {
			continue
		}
		var p *ir.Name
		if source := result.LengthParam; source != 0 {
			p, _ = fn.Type().Param(source - 1).Nname.(*ir.Name)
			if p == nil || p.Curfn != fn || p.Class != ir.PPARAM || p.Addrtaken() || writes().Reassigned(p) {
				return false
			}
		}
		for _, ret := range returns {
			at := r.flow.events[ret]
			if at == nil || len(ret.Results) == 0 {
				return false
			}
			v := ret.Results[j]
			if nilSlice(v) && p == nil {
				continue
			}
			x, call := sliceTransfer(v)
			if x == nil || result.ExplicitCap && !explicitCapacity(fn, call.Args[0], writes) {
				return false
			}
			if p != nil {
				if call.Args[0] != x {
					return false
				}
				work = append(work, allocationDemand{at, x, p})
			}
		}
	}
	return len(work) == 0 || r.verifyAllocations(pkg, work)
}

// A call cannot change a stable input header. The fresh owner has at
// least as much capacity as its own length, regardless of the caller's
// spare capacity. Either header may subsequently be rebound.
func (c *checker) resultExtent(p, src *ir.Name) {
	if src == nil || src.Curfn != c.fn || c.resliced[src] || src.Addrtaken() || src.IsClosureVar() || ir.Reassigned(src) {
		c.setExtent(p, extent{})
		return
	}
	n := c.extents[src].length
	c.setExtent(p, extent{n, n})
	c.recordResultLength(p, src, n)
}

func (c *checker) recordResultLength(p, src *ir.Name, n int64) {
	if invariant := c.moveLengths[p]; invariant != nil {
		invariant.minimum = n
	} else if c.resliced[p] {
		return
	}
	c.lengthOrder = append(c.lengthOrder, lengthPair{short: src, long: p, rate: 1})
	if !ir.Reassigned(p) {
		c.lengthOrder = append(c.lengthOrder, lengthPair{short: p, long: src, rate: 1})
	}
}
