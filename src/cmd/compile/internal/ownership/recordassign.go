// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A multi-name declaration may bind a new root and replace an existing
// one. Reserve only the new names. Neither the zero value of a new name
// nor an incoming value is available to the right-hand side.
func (sel recordSelection) recordDecls(fn *ir.Func, as *ir.AssignListStmt) map[*ir.Name]*ir.Decl {
	if !as.Def || len(as.Lhs) < 2 {
		return nil
	}
	for _, lhs := range as.Lhs {
		x, ok := lhs.(*ir.Name)
		if !ok || x.Addrtaken() || sel != nil && !sel[x] || !recordOperand(x.Type()) {
			return nil
		}
	}
	decls, ok := assignmentDecls(fn, as)
	if !ok {
		return nil
	}
	return decls
}

// Decide whether the entire declaration belongs to this forest before
// staging any literal. A receiver that must retain its identity or a
// source from an enclosing scope cannot be split by this assignment.
func (records localRecords) parallel(fn *ir.Func, as *ir.AssignListStmt) bool {
	if as.Op() != ir.OAS2 || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
		return false
	}
	if !as.Def {
		if len(as.Init()) != 0 {
			return false
		}
		p := records.place(as.Lhs[0])
		_, known := records[p.root]
		return p.parent != nil || known
	}
	fresh := false
	for i, lhs := range as.Lhs {
		x, ok := lhs.(*ir.Name)
		if !ok {
			return false
		}
		if _, known := records[x]; !known {
			return false
		}
		fresh = fresh || x.Defn == as
		y := as.Rhs[i]
		if !recordAllocation(fn, y) && !recordLiteralValue(y) {
			if _, src := records.source(y); src == nil {
				return false
			}
		}
	}
	return fresh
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

// recordStores keeps the original forest readable until the last
// store has been checked. A pending nil means a moved path. An absent
// entry still refers to the original value, including an implicit zero.
type recordStores struct {
	original localRecords
	pending  map[recordPlace]*localRecord
}

func (s recordStores) get(p recordPlace) *localRecord {
	if r, ok := s.pending[p]; ok {
		return r
	}
	return s.original.get(p)
}

// In x, x.f = y, z an inline field belongs to the location x and
// receives z after y has been stored there. A pointer dereference
// instead captures the original pointee before either store. This
// distinction applies at every level of a nested field or array path.
func (s recordStores) target(x ir.Node) recordPlace {
	if len(x.Init()) != 0 {
		return recordPlace{}
	}
	if name, ok := x.(*ir.Name); ok {
		if _, known := s.original[name]; known {
			return recordPlace{root: name}
		}
		return recordPlace{}
	}
	base, key := recordStep(x)
	if base == nil {
		return recordPlace{}
	}
	if base.Type().IsPtr() || base.Op() == ir.ODEREF {
		return recordPlace{parent: s.original.receiver(base), key: key}
	}
	if !recordType(base.Type()) {
		return recordPlace{}
	}
	p := s.target(base)
	if p == (recordPlace{}) {
		return p
	}
	parent, changed := s.pending[p]
	if !changed {
		parent = s.original.get(p)
		if parent == nil && p.parent != nil {
			// An omitted inline aggregate is born with its enclosing
			// value. A previously moved child must not be recreated.
			if _, known := p.parent.children[p.key]; !known {
				parent = newRecord(p.parent, p.parent.birth)
				s.pending[p] = parent
			}
		}
	}
	if parent == nil {
		return recordPlace{}
	}
	return recordPlace{parent: parent, key: key}
}

// Snapshot every source, then detach them together. Extracting a child
// alongside its parent leaves a hole in the parent. No live leaf is
// copied and the hole cannot be read until a later store fills it.
func (records localRecords) assignRecords(as *ir.AssignListStmt, fresh map[int]*localRecord) ([]*localRecord, bool) {
	stores := recordStores{records, make(map[recordPlace]*localRecord)}
	values := make([]*localRecord, len(as.Lhs))
	parents := make(map[*localRecord]*localRecord)
	for i, x := range as.Lhs {
		y := as.Rhs[i]
		if x.Type() == nil || !types.Identical(x.Type(), y.Type()) {
			return nil, false
		}
		value := fresh[i]
		if value == nil {
			from, src := records.source(y)
			if src == nil {
				return nil, false
			}
			value = src
			stores.pending[from] = nil
		}
		if _, duplicate := parents[value]; duplicate || !x.Type().IsPtr() && value.addressed() {
			return nil, false
		}
		parents[value] = nil
		values[i] = value
	}

	// Each intermediate store can displace a previous store. Keep
	// those subtrees alive through the whole assignment, since a later
	// destination may have captured a pointer into one of them.
	var displaced []*localRecord
	for i, x := range as.Lhs {
		to := stores.target(x)
		if to.parent == nil && to.root == nil {
			return nil, false
		}
		if old := stores.get(to); old != nil {
			if !x.Type().IsPtr() && old.addressed() {
				return nil, false
			}
			parents[old] = nil
			displaced = append(displaced, old)
		}
		stores.pending[to] = values[i]
		parents[values[i]] = to.parent
	}
	if !acyclicRecords(parents) {
		return nil, false
	}
	for p, v := range stores.pending {
		records.put(p, v)
	}
	for _, old := range displaced {
		old.parent = nil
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
