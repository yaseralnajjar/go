// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A slot can change owners while preserving its length. A different
// allocation may have less spare capacity, so keep only the length.
type moveLength struct {
	count   *ir.Name
	minimum int64
}

type moveLengths map[*ir.Name]*moveLength

func (lengths moveLengths) extent(x *ir.Name) extent {
	if fact := lengths[x]; fact != nil {
		return extent{fact.minimum, fact.minimum}
	}
	return extent{}
}

// For each owner acquired with a stable count, require every subsequent
// store to supply a header of that same length. Follow the staged moves
// through temporary slots, branches and loop backedges. An empty slot
// is never a witness, even if another path assigns it a sized buffer.
func (c *checker) inferMoveLengths() moveLengths {
	var lengths moveLengths
	writes := indexOracle(c.fn)
	for x, def := range c.frame {
		as, ok := def.(*ir.AssignStmt)
		if !ok || !c.resultSlices.Has(x) || !c.resliced[x] || x.Addrtaken() {
			continue
		}
		count := sliceCountSource(as, x)
		if count == nil || count.Curfn != c.fn || count.Addrtaken() || count.IsClosureVar() || writes().Reassigned(count) {
			continue
		}
		if lengths == nil {
			lengths = make(moveLengths)
		}
		lengths[x] = &moveLength{count: count}
	}
	if len(lengths) == 0 {
		return nil
	}
	r := new(valueFlow).graph(c.fn, nil)
	if r == nil {
		return nil
	}
	r.indexAllocations()
	checks := make(map[*ir.Name][]*valueProof)
	for p, stmt := range r.flow.stmt {
		directWrites(stmt, func(x *ir.Name) {
			fact := lengths[x]
			if fact == nil || stmt == c.frame[x] {
				return
			}
			src := copiedName(stmt, x)
			if src == nil || r.blocked[x] || r.blocked[fact.count] {
				delete(lengths, x)
				return
			}
			checks[x] = append(checks[x], r.require(r.need(p, src, valueGoal{allocation: fact.count})))
		})
	}
	r.solve()
	for x := range lengths {
		if len(checks[x]) == 0 || !allProven(checks[x]) {
			delete(lengths, x)
		}
	}
	return lengths
}

// Reconstruct the proof on the lowered body. Work backwards directly
// from each move, without the inference pass's block index. Only a
// checked acquisition using the same count may discharge a demand.
func (lengths moveLengths) verify(pkg *ir.Package, fn *ir.Func) bool {
	if len(lengths) == 0 {
		return true
	}
	writes := indexOracle(fn)
	defs := make(map[ir.Node]*flowPoint)
	for x, fact := range lengths {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || as.X != x || !as.Def || fact.count.Addrtaken() || writes().Reassigned(fact.count) {
			return false
		}
		defs[x.Defn] = nil
	}
	r := new(valueFlow).graph(fn, defs)
	if r == nil {
		return false
	}
	for x := range lengths {
		if defs[x.Defn] == nil {
			return false
		}
	}
	var work []allocationDemand
	for p, stmt := range r.flow.stmt {
		directWrites(stmt, func(x *ir.Name) {
			if fact := lengths[x]; fact != nil {
				work = append(work, allocationDemand{p, x, fact.count})
			}
		})
	}
	return r.verifyAllocations(pkg, work)
}

type allocationDemand struct {
	at       *flowPoint
	x, count *ir.Name
}

func (r *reachingValues) verifyAllocations(pkg *ir.Package, work []allocationDemand) bool {
	seen := make(map[allocationDemand]bool)
	for len(work) > 0 {
		d := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[d] {
			continue
		}
		seen[d] = true
		if d.x == nil || d.x.Addrtaken() || d.x.IsClosureVar() || r.blocked[d.x] || r.blocked[d.count] {
			return false
		}
		stmt := r.flow.stmt[d.at]
		if writesIndex(stmt, d.count, nil) {
			return false
		}
		if writesIndex(stmt, d.x, nil) {
			result := frameResult(stmt, d.x)
			call := result.Call
			if call == nil {
				return false
			}
			if m := pkg.OwnershipSliceMakes[call]; m != nil {
				if makeCount(m) != d.count || !verifiedSizedSlice(call, m) {
					return false
				}
				continue
			}
			if resultLengthSource(pkg, call, result.Index) == d.count {
				continue
			}
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || as.Def || !plainRuntimeCall(call, "ownershipMoveSlice", 4) {
				return false
			}
			d.x, _ = call.Args[0].(*ir.Name)
		}
		if d.at == r.entry || len(d.at.pred) == 0 {
			return false
		}
		for _, prev := range d.at.pred {
			work = append(work, allocationDemand{prev, d.x, d.count})
		}
	}
	return true
}
