// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A move inside a branch or loop must leave the same slots visible on
// all paths. Keep the source and destination trees in place and lower
// each assignment to simultaneous transfers between their leaves.
type recordEdge struct {
	dst, src *localRecord
	typ      *types.Type
}

type recordStore struct {
	block  *ir.BlockStmt
	edges  []recordEdge
	staged bool // all sources have private storage
}

// Resolve the whole statement before evaluating any operand. Inline
// paths and constant indices have no side effects. A literal will get
// its own slots, independent of the old destination.
func (roots localRecords) store(stmt ir.Node, lhs, rhs ir.Nodes) *recordStore {
	if len(lhs) == 0 || len(lhs) != len(rhs) || !recordType(lhs[0].Type()) {
		return nil
	}
	s := &recordStore{staged: true}
	for i, x := range lhs {
		y := rhs[i]
		if y == nil || !recordType(x.Type()) || x.Type() != y.Type() {
			return nil
		}
		e := recordEdge{dst: roots.receiver(x), typ: x.Type()}
		if e.dst == nil {
			return nil
		}
		if !recordLiteralValue(y) {
			e.src = roots.receiver(y)
			if e.src == nil {
				return nil
			}
			s.staged = false
		}
		s.edges = append(s.edges, e)
	}
	s.block = ir.NewBlockStmt(stmt.Pos(), nil)
	return s
}

// Stage in source order. A fault before the commit leaves the old
// paths untouched and unwinds precisely the initialized temporaries.
func (s *recordStore) stage(fn *ir.Func, rhs ir.Nodes, edit func(ir.Node) ir.Node, promoted promotedSlices) {
	for i := range s.edges {
		e := &s.edges[i]
		if e.src != nil {
			continue
		}
		y := rhs[i]
		birth := ir.NewBlockStmt(y.Pos(), nil)
		e.src = newRecord(nil, birth)
		var body ir.Nodes
		e.src.initialize(fn, y, &body, edit, promoted)
		s.block.List.Append(birth.List...)
		s.block.List.Append(body...)
	}
}

type recordJoins []*recordStore

// A later statement can introduce a path needed on the next trip
// around a loop. Propagate each materialized path along its outgoing
// edges. When an inline child becomes visible, connect the children
// too. An edge receives each path once, either when it is connected
// or when the path is added. No array is expanded to its bound.
func (joins recordJoins) lower(fn *ir.Func, promoted promotedSlices) {
	if len(joins) == 0 {
		return
	}
	type link struct {
		dst *localRecord
		at  *ir.BlockStmt
	}
	type projection struct {
		link
		src *localRecord
		key recordKey
		typ *types.Type
	}
	var pending []projection
	next := make(map[*localRecord][]link)
	connect := func(l link, src *localRecord, t *types.Type) {
		next[src] = append(next[src], l)
		src.paths(t, func(k recordKey, elem *types.Type) {
			pending = append(pending, projection{l, src, k, elem})
		})
	}
	for _, j := range joins {
		for _, e := range j.edges {
			connect(link{e.dst, j.block}, e.src, e.typ)
		}
	}
	for len(pending) > 0 {
		p := pending[0]
		pending = pending[1:]
		dst, k := p.dst, p.key
		if child, ok := p.src.children[k]; ok {
			if child == nil || !recordType(p.typ) {
				reject(p.at, "conditional record transfer requires intact inline paths")
				return
			}
			d, known := dst.children[k]
			if !known {
				d = newRecord(dst, dst.birth)
				dst.children[k] = d
			} else if d == nil {
				reject(p.at, "conditional record transfer into a moved path")
				return
			}
			connect(link{d, p.at}, child, p.typ)
			if known {
				continue
			}
		} else {
			if dst.fields[k] != nil {
				continue
			}
			dst.zeroField(fn, k, p.typ, promoted)
		}
		for _, to := range next[dst] {
			pending = append(pending, projection{to, dst, k, p.typ})
		}
	}
	for _, j := range joins {
		j.commit()
	}
}

// Each source is now a slot or an implicit zero. Fresh literals can
// commit field by field because every input is private. Otherwise, reading
// and writing the scalar slots cannot affect the owner slots. Keep the
// owners in one assignment so replacement checks see the full rotation,
// including repeated destinations and transfers across record boundaries.
func (j *recordStore) commit() {
	pos := j.block.Pos()
	var scalarDst, scalarSrc, ownerDst, ownerSrc ir.Nodes
	var visit func(*localRecord, *localRecord, *types.Type)
	visit = func(dst, src *localRecord, t *types.Type) {
		dst.paths(t, func(k recordKey, elem *types.Type) {
			if child, ok := dst.children[k]; ok {
				if child == nil || !recordType(elem) {
					reject(j.block, "conditional record transfer requires intact inline paths")
					return
				}
				var source *localRecord
				if src != nil {
					source = src.children[k]
				}
				visit(child, source, elem)
				return
			}
			x := dst.fields[k]
			var y ir.Node
			if src != nil && src.fields[k] != nil {
				y = src.fields[k]
			} else {
				y = ir.NewZero(pos, elem)
			}
			switch {
			case j.staged:
				j.block.List.Append(typecheck.Stmt(ir.NewAssignStmt(pos, x, y)))
			case scalar(elem):
				scalarDst = append(scalarDst, x)
				scalarSrc = append(scalarSrc, y)
			case pointer(elem):
				ownerDst = append(ownerDst, x)
				ownerSrc = append(ownerSrc, y)
			default:
				reject(j.block, "conditional record transfer requires scalar or pointer fields")
			}
		})
	}
	for _, e := range j.edges {
		visit(e.dst, e.src, e.typ)
	}
	emit := func(lhs, rhs ir.Nodes) {
		if len(lhs) == 1 {
			j.block.List.Append(typecheck.Stmt(ir.NewAssignStmt(pos, lhs[0], rhs[0])))
		} else if len(lhs) > 1 {
			j.block.List.Append(typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)))
		}
	}
	emit(scalarDst, scalarSrc)
	emit(ownerDst, ownerSrc)
}

// Visit materialized paths in declaration order, independently of map
// iteration order. An absent array element costs no space or time.
func (r *localRecord) paths(t *types.Type, visit func(recordKey, *types.Type)) {
	if t.IsStruct() {
		for _, f := range t.Fields() {
			k := recordKey{field: f}
			if _, ok := r.children[k]; ok || r.fields[k] != nil {
				visit(k, f.Type)
			}
		}
		return
	}
	indices := make([]int64, 0, len(r.fields)+len(r.children))
	for k := range r.fields {
		indices = append(indices, k.index)
	}
	for k := range r.children {
		indices = append(indices, k.index)
	}
	slices.Sort(indices)
	for _, i := range indices {
		visit(recordKey{index: i}, t.Elem())
	}
}
