// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Keep the binding and its guard through cleanup and channel lowering.
// A range rebinds its value at the start of every iteration.
type entryBinding struct {
	stmt         ir.Node
	value, table *ir.Name
}

func (b entryBinding) definition() ir.Node {
	switch n := b.stmt.(type) {
	case *ir.IfStmt:
		def := b.value.Defn
		if def == nil || len(n.Init()) > 1 || len(n.Init()) == 1 && n.Init()[0] != def {
			return nil
		}
		if loan := guardedEntry(def, n); loan != nil && loan.value == b.value && loan.index.X == b.table {
			return def
		}
	case *ir.RangeStmt:
		if n.Def && n.X == b.table && n.Value == b.value {
			return n
		}
	}
	return nil
}

func verifyEntries(fn *ir.Func, entries []entryBinding) bool {
	g := newForwardGraph()
	for _, b := range entries {
		g.uses[b.value] = nil
		g.uses[b.table] = nil
	}
	start := g.list(fn.Body, nil, flowTargets{})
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
		def := b.definition()
		if def == nil || defs[b.stmt] == nil || defs[def] == nil || !g.validEntry(b, start, defs[def]) {
			return false
		}
	}
	return true
}

// Walk forward from function entry and from every table access. Each
// path to a projection must cross a fresh binding first. Checking the
// invalidating point itself excludes unordered uses in the same statement.
// The source check instead follows predecessors from each projection.
func (g *flowGraph) validEntry(b entryBinding, start, def *flowPoint) bool {
	work := []*flowPoint{start}
	for _, p := range g.uses[b.table] {
		if p.accessesTable(b.table) {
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
