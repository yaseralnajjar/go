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
	if len(lhs) == 0 || len(lhs) != len(rhs) || !recordOperand(lhs[0].Type()) {
		return nil
	}
	s := &recordStore{staged: true}
	for i, x := range lhs {
		y := rhs[i]
		if y == nil || !recordOperand(x.Type()) || x.Type() != y.Type() {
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
		if t.IsPtr() {
			t = t.Elem()
		}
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
			if child == nil || !recordOperand(p.typ) {
				reject(p.at, "conditional record transfer requires intact paths")
				return
			}
			d, known := dst.children[k]
			if !known {
				if p.typ.IsPtr() {
					reject(p.at, "conditional record transfer needs matching pointer paths")
					return
				}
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

// Permuting pointers by moving the contents of their private objects
// is valid only when every old object has exactly one new position.
// In particular, p = q would leave q as an alias. Disallow overlapping
// destinations too: a store through p in the same assignment as a
// change to p would need to follow the captured, outgoing pointer.
func (s *recordStore) permutation(objects []recordEdge) bool {
	sources := make(map[*localRecord]bool, len(objects))
	targets := make(map[*localRecord]bool, len(objects))
	for _, e := range objects {
		if sources[e.src] || targets[e.dst] {
			return false
		}
		sources[e.src], targets[e.dst] = true, true
	}
	for src := range sources {
		if !targets[src] {
			return false
		}
	}
	roots := make(map[*localRecord]bool, len(s.edges))
	for _, e := range s.edges {
		if roots[e.dst] {
			return false
		}
		roots[e.dst] = true
	}
	for dst := range roots {
		for p := dst.parent; p != nil; p = p.parent {
			if roots[p] {
				return false
			}
		}
	}
	return true
}

// Each source is now a slot or an implicit zero. Fresh literals can
// commit field by field because every input is private. Otherwise, reading
// and writing leaf slots cannot affect the slots of any other class.
// Preserve each parallel assignment until its own analysis sees the
// whole rotation, including both components of each error. A string
// header is copyable only if the snapshot checks permit all its uses.
func (j *recordStore) commit() {
	pos := j.block.Pos()
	var scalarDst, scalarSrc, textDst, textSrc, errorDst, errorSrc ir.Nodes
	var ownerDst, ownerSrc, sliceDst, sliceSrc ir.Nodes
	var objects []recordEdge
	var visit func(*localRecord, *localRecord, *types.Type, bool)
	visit = func(dst, src *localRecord, t *types.Type, relocated bool) {
		if t.IsPtr() {
			if src == nil {
				reject(j.block, "conditional record transfer needs matching pointer paths")
				return
			}
			objects = append(objects, recordEdge{dst, src, t})
			return
		}
		dst.paths(t, func(k recordKey, elem *types.Type) {
			if child, ok := dst.children[k]; ok {
				if child == nil || !recordOperand(elem) {
					reject(j.block, "conditional record transfer requires intact paths")
					return
				}
				var source *localRecord
				if src != nil {
					source = src.children[k]
				}
				visit(child, source, elem, relocated)
				return
			}
			x := dst.fields[k]
			if relocated && x.Addrtaken() {
				reject(j.block, "cannot relocate an addressed record field")
				return
			}
			var y ir.Node
			if src != nil && src.fields[k] != nil {
				y = src.fields[k]
			} else {
				y = ir.NewZero(pos, elem)
			}
			switch {
			case j.staged:
				j.block.List.Append(typecheck.Stmt(ir.NewAssignStmt(pos, x, y)))
			case elem == types.ErrorType:
				errorDst = append(errorDst, x)
				errorSrc = append(errorSrc, y)
			case scalar(elem):
				scalarDst = append(scalarDst, x)
				scalarSrc = append(scalarSrc, y)
			case elem.IsString():
				textDst = append(textDst, x)
				textSrc = append(textSrc, y)
			case pointer(elem):
				ownerDst = append(ownerDst, x)
				ownerSrc = append(ownerSrc, y)
			case fixedSlice(elem):
				sliceDst = append(sliceDst, x)
				sliceSrc = append(sliceSrc, y)
			default:
				reject(j.block, "unsupported field in conditional record transfer")
			}
		})
	}
	for _, e := range j.edges {
		visit(e.dst, e.src, e.typ, false)
	}
	// Unlike an inline type, a finite value of a recursive type can
	// have arbitrary depth. Follow pointer edges iteratively.
	for i := 0; i < len(objects); i++ {
		e := objects[i]
		visit(e.dst, e.src, e.typ.Elem(), e.dst != e.src)
	}
	if len(objects) > 0 && !j.permutation(objects) {
		reject(j.block, "conditional pointer transfer requires a permutation of disjoint record paths")
		return
	}
	emit := func(lhs, rhs ir.Nodes) {
		if len(lhs) == 1 {
			j.block.List.Append(typecheck.Stmt(ir.NewAssignStmt(pos, lhs[0], rhs[0])))
		} else if len(lhs) > 1 {
			j.block.List.Append(typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)))
		}
	}
	emit(scalarDst, scalarSrc)
	emit(textDst, textSrc)
	emit(errorDst, errorSrc)
	emit(ownerDst, ownerSrc)
	emit(sliceDst, sliceSrc)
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
