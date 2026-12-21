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

// A conditional store cannot reattach a subtree at compile time. Keep
// one destination slot per path across all incoming edges. Stage the
// literal in independent locals, so a fault during evaluation leaves
// the old record intact and unwinds only the initialized temporaries.
type recordStore struct {
	dst    *localRecord
	typ    *types.Type
	block  *ir.BlockStmt
	values map[*ir.Name]*ir.Name
}

func (s *recordStore) stage(fn *ir.Func, rhs ir.Node, edit func(ir.Node) ir.Node, promoted promotedSlices) {
	birth := ir.NewBlockStmt(rhs.Pos(), nil)
	src := newRecord(nil, birth)
	src.initialize(fn, rhs, &s.block.List, edit, promoted)
	s.block.List = append(birth.List, s.block.List...)
	s.values = make(map[*ir.Name]*ir.Name)
	s.bind(fn, s.dst, src, s.typ, promoted)
}

// Materialize destinations in the enclosing scope, including fields
// which first appear in just one arm. Traverse arrays sparsely.
func (s *recordStore) bind(fn *ir.Func, dst, src *localRecord, t *types.Type, promoted promotedSlices) {
	src.paths(t, func(k recordKey, elem *types.Type) {
		if child := src.children[k]; child != nil {
			if !recordType(elem) {
				reject(s.block, "conditional record store requires inline paths")
				return
			}
			if _, ok := dst.children[k]; !ok {
				dst.children[k] = newRecord(dst, dst.birth)
			}
			if next := dst.children[k]; next != nil {
				s.bind(fn, next, child, elem, promoted)
			}
			return
		}
		x := dst.zeroField(fn, k, elem, promoted)
		s.values[x] = src.fields[k]
	})
}

// Finish only after seeing every arm and the entire loop. A later
// statement may materialize a field omitted from this literal whose
// value must be cleared on the next iteration.
func (s *recordStore) commit(dst *localRecord, t *types.Type) {
	dst.paths(t, func(k recordKey, elem *types.Type) {
		if child, ok := dst.children[k]; ok {
			if child == nil || !recordType(elem) {
				reject(s.block, "conditional record store requires intact inline paths")
				return
			}
			s.commit(child, elem)
			return
		}
		x := dst.fields[k]
		pos := s.block.Pos()
		var v ir.Node
		if y := s.values[x]; y != nil {
			v = y
		} else {
			v = ir.NewZero(pos, elem)
		}
		s.block.List.Append(typecheck.Stmt(ir.NewAssignStmt(pos, x, v)))
	})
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
