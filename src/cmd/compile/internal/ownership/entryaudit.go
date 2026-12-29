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

// Keep the binding and its guard through cleanup and channel lowering.
// A range rebinds its value at the start of every iteration.
type entryBinding struct {
	stmt         ir.Node
	value, table *ir.Name
	status       *ir.Name // comma-ok result, if any
}

func (b entryBinding) definition() (ir.Node, *ir.IndexExpr) {
	switch n := b.stmt.(type) {
	case *ir.IfStmt:
		def := b.value.Defn
		if def == nil || len(n.Init()) > 1 || len(n.Init()) == 1 && n.Init()[0] != def {
			return nil, nil
		}
		if loan := entrySource(def); loan != nil && loan.status == b.status && loan.value == b.value && loan.index.X == b.table {
			return def, loan.index
		}
	case *ir.RangeStmt:
		if n.Def && n.X == b.table && n.Value == b.value {
			return n, nil
		}
	}
	return nil, nil
}

func verifyEntries(fn *ir.Func, entries []entryBinding) bool {
	g := newForwardGraph()
	g.keys = make(entryKeys)
	for _, b := range entries {
		g.uses[b.value] = nil
		g.uses[b.table] = nil
		if b.status != nil {
			g.uses[b.status] = nil
		}
	}
	// Preserve both outcomes even if one leaves the function.
	start := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid || start == nil {
		return false
	}
	defs := make(map[ir.Node]*flowPoint)
	for p, stmt := range g.forward.stmt {
		if _, ok := defs[stmt]; ok {
			defs[stmt] = nil
		} else {
			defs[stmt] = p
		}
	}
	for _, b := range entries {
		def, idx := b.definition()
		if def == nil || defs[b.stmt] == nil || defs[def] == nil {
			return false
		}
		var key constant.Value
		if idx != nil {
			key = entryKey(b.table, idx.Index)
		}
		// Try the ordinary lookup first. A payload larger than a word
		// already has its own allocation. For an inline payload repeat
		// the proof with a fixed address only if growth could matter.
		external := b.value.Type().Elem().Size() > int64(types.PtrSize)
		if g.validEntry(b, start, defs[def], defs[b.stmt], key, external) {
			continue
		}
		if external || key == nil || !g.validEntry(b, start, defs[def], defs[b.stmt], key, true) {
			return false
		}
		pkg := typecheck.Target
		if pkg.OwnershipMapPins == nil {
			pkg.OwnershipMapPins = make(map[*ir.Func]map[*ir.IndexExpr]ir.OwnershipMapPin)
		}
		if pkg.OwnershipMapPins[fn] == nil {
			pkg.OwnershipMapPins[fn] = make(map[*ir.IndexExpr]ir.OwnershipMapPin)
		}
		pkg.OwnershipMapPins[fn][idx] = ir.OwnershipMapPin{Table: b.table, Key: idx.Index}
	}
	return true
}

// missingOutcome interprets just the first branch instruction, independently
// of the source condition. The graph has already inverted the destinations
// for ! and represented the remaining operands by their own control flow.
func (b entryBinding) missingOutcome(test ir.Node) (bool, bool) {
	if b.status == nil {
		if nilOperand(test) != b.value {
			return false, false
		}
		return test.Op() == ir.OEQ, true
	}
	if test == b.status {
		return false, true
	}
	cmp, ok := test.(*ir.BinaryExpr)
	if !ok || (cmp.Op() != ir.OEQ && cmp.Op() != ir.ONE) || len(cmp.Init()) != 0 {
		return false, false
	}
	x, y := cmp.X, cmp.Y
	if y == b.status {
		x, y = y, x
	}
	if x != b.status || len(y.Init()) != 0 || !ir.IsConst(y, constant.Bool) {
		return false, false
	}
	// The status of a missing entry is false.
	return (cmp.Op() == ir.OEQ) != ir.BoolVal(y), true
}

// Before the first test, neither result may be read or changed. Walk
// from the actual definition, stopping at the test or a fresh lookup.
// Paths that return early need not reach the test at all.
func (f *forwardFlow) pendingEntry(b entryBinding, def, test *flowPoint) bool {
	next := f.next[def]
	if len(next) == 1 && next[0] == test {
		return true
	}
	work := append([]*flowPoint(nil), next...)
	seen := make(map[*flowPoint]bool)
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if p == test || p == def || seen[p] {
			continue
		}
		seen[p] = true
		if p.def != nil && (p.def == b.value || p.def == b.status) {
			return false
		}
		for _, u := range p.uses {
			if u.root == b.value || u.root == b.status {
				return false
			}
		}
		work = append(work, f.next[p]...)
	}
	return true
}

// Walk forward from function entry, table accesses and the edge taken
// on a failed lookup. Each path from these points to a projection must
// cross a fresh binding first. Include the invalidating point itself to
// exclude unordered uses in the same statement. The source check instead
// follows predecessors from each projection.
func (g *flowGraph) validEntry(b entryBinding, start, def, test *flowPoint, key constant.Value, stable bool) bool {
	work := []*flowPoint{start}
	if _, ok := b.stmt.(*ir.IfStmt); ok {
		f := g.forward
		miss, ok := b.missingOutcome(f.predicate[test])
		next := f.next[test]
		if !ok || len(next) == 0 || len(next) > 2 || !f.pendingEntry(b, def, test) {
			return false
		}
		// With a single successor the two outcomes have rejoined.
		// The graph has an explicit exit, so no edge was discarded.
		failed := next[0]
		if !miss && len(next) == 2 {
			failed = next[1]
		}
		work = append(work, failed)
	}
	for _, p := range g.uses[b.table] {
		if g.keys.conflict(p, b.table, key, stable) {
			work = append(work, p)
		}
	}
	seen := make(map[*flowPoint]bool)
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[p] || p == def {
			continue
		}
		seen[p] = true
		for _, u := range p.uses {
			if u.root == b.value {
				return false
			}
		}
		work = append(work, g.forward.next[p]...)
	}
	return true
}
