// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Error inference operates on local names. Select records with inline
// error fields so the common record splitter can give each path its own
// name before inference. Only follow inline edges: a pointer field has
// a separate allocation and may lead back to the same type.
type errorRecordTypes map[*types.Type]bool

func (m errorRecordTypes) contains(t *types.Type) bool {
	if t == types.ErrorType {
		return true
	}
	if !t.IsStruct() && !t.IsArray() {
		return false
	}
	if found, ok := m[t]; ok {
		return found
	}
	var found bool
	if t.IsArray() {
		found = m.contains(t.Elem())
	} else {
		for _, f := range t.Fields() {
			if m.contains(f.Type) {
				found = true
				break
			}
		}
	}
	m[t] = found
	return found
}

func (m errorRecordTypes) selectRoots(fn *ir.Func) recordSelection {
	var roots recordSelection
	for _, x := range fn.Dcl {
		if x.Class != ir.PAUTO || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() {
			continue
		}
		t := x.Type()
		if t.IsPtr() {
			t = t.Elem()
		}
		if (t.IsStruct() || t.IsArray()) && m.contains(t) {
			if roots == nil {
				roots = make(recordSelection)
			}
			roots[x] = true
		}
	}
	return roots
}
