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

func parallelRecordStore(as *ir.AssignListStmt) bool {
	return as.Op() == ir.OAS2 && !as.Def && len(as.Init()) == 0 && len(as.Lhs) > 1 && len(as.Lhs) == len(as.Rhs)
}

// A parallel record transfer must belong entirely to the current
// forest. Do not stage unrelated literals while splitting another
// group of roots in the same block.
func (records localRecords) destination(x ir.Node) bool {
	p := records.place(x)
	return p.parent != nil || records[p.root] != nil
}

// stageRecords evaluates literals in order, each in a separate tree.
// The new leaves enter the usual cleanup scope. If a later initializer
// panics, no destination has changed yet.
func stageRecords(fn *ir.Func, as *ir.AssignListStmt, init func(*localRecord, ir.Node) *localRecord) map[int]*localRecord {
	var fresh map[int]*localRecord
	for i, y := range as.Rhs {
		if !recordAllocation(fn, y) && !recordLiteralValue(y) {
			continue
		}
		if fresh == nil {
			fresh = make(map[int]*localRecord)
		}
		fresh[i] = init(newRecord(nil, ir.NewBlockStmt(y.Pos(), nil)), y)
	}
	return fresh
}

// assignRecords handles a parallel assignment between direct record
// paths. Evaluate every destination against the original forest. In
// p, p.left = q, r the second store must still target the old p.
//
// Apart from the staged literals, operands are direct paths with no
// side effects. Resolve paths and check the final parent links before
// detaching any owners.
// Retire displaced subtrees only after all stores have committed.
func (records localRecords) assignRecords(as *ir.AssignListStmt, fresh map[int]*localRecord) ([]*localRecord, bool) {
	moves := make([]recordTransfer, len(as.Lhs))
	last := make(map[recordPlace]*localRecord)
	sources := make(map[*localRecord]bool)
	inline := make(map[*localRecord]bool)
	parents := make(map[*localRecord]*localRecord)
	for i, x := range as.Lhs {
		y := as.Rhs[i]
		if x.Type() == nil || !types.Identical(x.Type(), y.Type()) {
			return nil, false
		}
		var from recordPlace
		value := fresh[i]
		if value == nil {
			from, value = records.source(y)
		}
		if value == nil || sources[value] {
			return nil, false
		}
		to, old := records.source(x)
		// A missing pointer field can receive its first owner. A
		// missing root may instead be an unrelated local or global.
		if old == nil && (to.parent == nil || !x.Type().IsPtr()) {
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
		last[to] = value
		moves[i] = recordTransfer{from, to, value}
	}
	for _, m := range moves {
		// An inline value assignment changes the contents of a
		// location. A saved pointer instead retains the old object.
		// Extracting a child and moving its parent pointer is safe:
		// detaching the sources leaves a hole in the moved tree.
		// A subsequent read of that path requires a new store.
		for a := m.from.parent; a != nil; a = a.parent {
			if inline[a] {
				return nil, false
			}
		}
		for a := m.to.parent; a != nil; a = a.parent {
			if inline[a] {
				return nil, false
			}
		}
		// Only the last store at a place survives. Each intermediate
		// value becomes a detached root when the next store displaces
		// it. No operation can observe the intermediate links.
		if last[m.to] == m.value {
			parents[m.value] = m.to.parent
		} else {
			parents[m.value] = nil
		}
	}
	if !acyclicRecords(parents) {
		return nil, false
	}

	for _, m := range moves {
		if m.from != (recordPlace{}) {
			records.put(m.from, nil)
		}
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
