// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A zero entry makes no promise. A positive entry means len(result)
// equals len(parameter) on every return. The storage is independent.
func validSliceLengths(sig *types.Type, fact ir.OwnershipSummary) bool {
	if fact.Result != ownedSliceResult || fact.Unwinds || fact.ErrorResult || fact.Length != nil ||
		len(fact.SliceLengths) != sig.NumResults() {
		return false
	}
	found := false
	for j, source := range fact.SliceLengths {
		if source == 0 {
			continue
		}
		if source < 1 || source > sig.NumParams() || !fixedSlice(sig.Result(j).Type) {
			return false
		}
		t := sig.Param(source - 1).Type
		if !view(t) && !t.IsString() {
			return false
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
	sources := pkg.OwnershipSummaries[fn].SliceLengths
	if result < 0 || result >= len(sources) || sources[result] <= 0 || sources[result] > len(call.Args) {
		return nil
	}
	x, _ := call.Args[sources[result]-1].(*ir.Name)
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

// Follow one path to nominate a parameter, then check every
// reaching definition of every return. Forwarding calls can rely only
// on previously checked groups, never on a recursive assumption.
func inferSliceLengths(pkg *ir.Package, checked []*ir.Func) {
	ir.VisitFuncsBottomUp(checked, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			fact := pkg.OwnershipSummaries[fn]
			if fact.Result != ownedSliceResult || fact.Unwinds || fact.ErrorResult || fn.Type().NumParams() == 0 {
				continue
			}
			if sources := sliceResultLengths(fn); sources != nil {
				fact.SliceLengths = sources
				saveSummary(pkg, fn, fact)
			}
		}
	})
}

func sliceResultLengths(fn *ir.Func) []int {
	returns, r := lengthReturns(fn)
	if r == nil || len(returns[0].Results) == 0 {
		return nil
	}
	r.indexAllocations()
	r.parent = r.flow.predecessorTree(r.entry)
	writes := indexOracle(fn)
	var sources []int
	for j, result := range fn.Type().Results() {
		x, ok := returns[0].Results[j].(*ir.Name)
		if !result.Type.IsSlice() || !ok {
			continue
		}
		p := r.candidate(r.flow.events[returns[0]], x, sliceCountSource)
		if p == nil || p.Curfn != fn || p.Class != ir.PPARAM || p.Addrtaken() || p.IsClosureVar() ||
			!view(p.Type()) && !p.Type().IsString() || r.blocked[p] || writes().Reassigned(p) {
			continue
		}
		if !r.provesResult(returns, j, valueGoal{allocation: p}) {
			continue
		}
		for i, param := range fn.Type().Params() {
			if param.Nname == p {
				if sources == nil {
					sources = make([]int, fn.Type().NumResults())
				}
				sources[j] = i + 1
				break
			}
		}
	}
	return sources
}

// Rebuild each published relationship after lowering, including the
// actual header passed to the runtime on each successful transfer.
func verifyResultLengths(pkg *ir.Package, fn *ir.Func, fact ir.OwnershipSummary) bool {
	if !validSliceLengths(fn.Type(), fact) {
		return false
	}
	returns, r := lengthReturns(fn)
	if r == nil {
		return false
	}
	writes := indexOracle(fn)
	var work []allocationDemand
	for j, source := range fact.SliceLengths {
		if source == 0 {
			continue
		}
		p, _ := fn.Type().Param(source - 1).Nname.(*ir.Name)
		if p == nil || p.Curfn != fn || p.Class != ir.PPARAM || p.Addrtaken() || writes().Reassigned(p) {
			return false
		}
		for _, ret := range returns {
			at := r.flow.events[ret]
			if at == nil || len(ret.Results) == 0 {
				return false
			}
			x, call := sliceTransfer(ret.Results[j])
			if x == nil || call.Args[0] != x {
				return false
			}
			work = append(work, allocationDemand{at, x, p})
		}
	}
	return r.verifyAllocations(pkg, work)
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
