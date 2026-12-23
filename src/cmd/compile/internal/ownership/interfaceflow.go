// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A chain of local definitions gives a candidate type for a formal
// parameter. Only a single-slot binding may actually be forwarded.
// Memoize the type alone. A copy must read its source at run time.
type receiverOrigins map[*ir.Name]*types.Type

func (m receiverOrigins) lookup(x *ir.Name) *types.Type {
	var path []*ir.Name
	var t *types.Type
	for x != nil && x.Class == ir.PAUTO && !x.IsClosureVar() && !x.AutoTemp() && !x.Addrtaken() && x.Type().IsInterface() {
		if known, ok := m[x]; ok {
			t = known
			break
		}
		m[x] = nil // reject a cycle of uninitialized definitions
		path = append(path, x)
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x {
			break
		}
		if src := interfaceSource(as.Y, x.Type()); src != nil {
			t = src.Type()
			break
		}
		next, ok := as.Y.(*ir.Name)
		if !ok || next.Curfn != x.Curfn || !types.Identical(next.Type(), x.Type()) {
			break
		}
		x = next
	}
	for _, v := range path {
		m[v] = t
	}
	return t
}

// Each edge is a Go value copy. Propagation is directional, so adding
// a type at the destination never widens the original receiver.
type receiverSet struct {
	types  []*types.Type
	copies []*receiverSet
}

func (s *receiverSet) include(t *types.Type) bool {
	for _, old := range s.types {
		if types.Identical(t, old) {
			return true
		}
	}
	// Only value slots can be inactive at dispatch.
	if len(s.types) == 4 || len(s.types) != 0 && (t.IsPtr() || s.types[0].IsPtr()) {
		return false
	}
	s.types = append(s.types, t)
	return true
}

// Visit each edge once per concrete type, including in cycles. Start in
// declaration order so tag layout is independent of map iteration.
func resolveReceivers(sets []*receiverSet) *receiverSet {
	type fact struct {
		set *receiverSet
		typ *types.Type
	}
	var work []fact
	for _, s := range sets {
		for _, t := range s.types {
			work = append(work, fact{s, t})
		}
	}
	for len(work) != 0 {
		f := work[0]
		work = work[1:]
		for _, dst := range f.set.copies {
			n := len(dst.types)
			if !dst.include(f.typ) {
				return dst
			}
			if len(dst.types) != n {
				work = append(work, fact{dst, f.typ})
			}
		}
	}
	return nil
}
