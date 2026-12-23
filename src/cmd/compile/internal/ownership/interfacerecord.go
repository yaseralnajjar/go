// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Interface specialization and error inference both operate on local
// names. Expose their slots before either pass builds its forwarding
// graph. Follow inline fields only. Pointer edges lead to independent
// allocations and can point back to this same record type.
type interfaceRecordTypes map[*types.Type]bool

func (m interfaceRecordTypes) contains(t *types.Type) bool {
	if t == types.ErrorType || interfaceParameterType(t) {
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

func (m interfaceRecordTypes) selectRoots(fn *ir.Func) recordSelection {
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
