// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

type recordTransfer struct {
	from, to recordPlace
	value    *localRecord
}

// assignRecords handles a parallel assignment between direct record
// paths. Evaluate every destination against the original forest. In
// p, p.left = q, r the second store must still target the old p.
//
// The supported operands have no side effects. Resolve all paths and
// validate the final parent links before detaching a single owner.
// Retire displaced subtrees only after all stores have committed.
func (records localRecords) assignRecords(as *ir.AssignListStmt) ([]*localRecord, bool) {
	if as.Op() != ir.OAS2 || as.Def || len(as.Init()) != 0 || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
		return nil, false
	}
	moves := make([]recordTransfer, len(as.Lhs))
	dest := make(map[recordPlace]bool)
	sources := make(map[*localRecord]bool)
	inline := make(map[*localRecord]bool)
	parents := make(map[*localRecord]*localRecord)
	for i, x := range as.Lhs {
		y := as.Rhs[i]
		if x.Type() == nil || !types.Identical(x.Type(), y.Type()) {
			return nil, false
		}
		from, value := records.source(y)
		if value == nil || sources[value] {
			return nil, false
		}
		to, old := records.source(x)
		// A missing pointer field can receive its first owner. A
		// missing root may instead be an unrelated local or global.
		if dest[to] || old == nil && (to.parent == nil || !x.Type().IsPtr()) {
			return nil, false
		}
		if !x.Type().IsPtr() {
			if old.addressed() || value.addressed() {
				return nil, false
			}
			inline[old], inline[value] = true, true
		}
		if old != nil {
			parents[old] = nil
		}
		sources[value] = true
		dest[to] = true
		moves[i] = recordTransfer{from, to, value}
	}
	for _, m := range moves {
		// An inline value assignment changes the contents of a
		// location. A saved pointer instead retains the old object.
		// Never move both a subtree and one of its descendants.
		for a := m.from.parent; a != nil; a = a.parent {
			if sources[a] || inline[a] {
				return nil, false
			}
		}
		for a := m.to.parent; a != nil; a = a.parent {
			if inline[a] {
				return nil, false
			}
		}
		parents[m.value] = m.to.parent
	}
	if !acyclicRecords(parents) {
		return nil, false
	}

	for _, m := range moves {
		records.put(m.from, nil)
	}
	var displaced []*localRecord
	for _, m := range moves {
		if old := records.get(m.to); old != nil {
			old.parent = nil
			displaced = append(displaced, old)
		}
		records.put(m.to, m.value)
	}
	return displaced, true
}

// Every new cycle must include a changed edge. Mark the nodes reached
// from each start. Joining an earlier walk is safe, but revisiting a
// node in the current walk would leave the component without a root.
func acyclicRecords(parents map[*localRecord]*localRecord) bool {
	seen := make(map[*localRecord]*localRecord)
	for start := range parents {
		for p := start; p != nil; {
			if prev := seen[p]; prev != nil {
				if prev == start {
					return false
				}
				break
			}
			seen[p] = start
			if parent, changed := parents[p]; changed {
				p = parent
			} else {
				p = p.parent
			}
		}
	}
	return true
}
