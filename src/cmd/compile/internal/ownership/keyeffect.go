// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"slices"
)

type keyStore struct {
	table *ir.Name
	key   ir.Node
}

// A key stored by a helper can outlive the helper. Substitute the actual key
// at each call until reaching the owner of the key or table. A local
// key in a borrowed table must be removed before its owner expires.
// A parameter stored in a local table already lives long enough.
func recordKeyEffects(pkg *ir.Package, checked []*ir.Func, stores []keyStore) {
	if len(stores) == 0 && len(pkg.OwnershipMapArgs) == 0 {
		return
	}
	type slot struct {
		fn    *ir.Func
		index int
	}
	type edge struct {
		call  *ir.CallExpr
		table *ir.Name
	}
	type retained struct {
		slot
		key int
	}
	var queue []retained
	var callers map[slot][]edge
	for call, args := range pkg.OwnershipMapArgs {
		for _, a := range args {
			if !identityMap(a.Map.Type()) {
				continue
			}
			s := slot{a.Target.Func, a.Index}
			if callers == nil {
				callers = make(map[slot][]edge)
			}
			if len(callers[s]) == 0 {
				// Imported rows are already complete.
				for _, j := range pkg.OwnershipSummaries[s.fn].RetainedKeys[s.index] {
					queue = append(queue, retained{s, j})
				}
			}
			callers[s] = append(callers[s], edge{call, a.Map})
		}
	}
	seen := make(map[retained]bool)
	add := func(m *ir.Name, key ir.Node) {
		if key == nil {
			reject(m, "missing retained key operand")
			return
		}
		if !borrowedKey(m.Curfn, key) {
			if recordLocalKey(pkg, m, key, true) {
				return
			}
			reject(key, "retained pointer key must be nil or a stable parameter or local owner")
			return
		}
		if m.Class == ir.PAUTO || ir.IsNil(key) {
			return
		}
		fn := m.Curfn
		i, j := rangeParam(fn, m), rangeParam(fn, key)
		rows := pkg.OwnershipSummaries[fn].RetainedKeys
		if _, ok := rows[i]; !ok || j < 0 {
			reject(m, "cannot verify retained key in map parameter")
			return
		}
		item := retained{slot{fn, i}, j}
		if !seen[item] {
			seen[item] = true
			rows[i] = append(rows[i], j)
			queue = append(queue, item)
		}
	}
	for _, s := range stores {
		add(s.table, s.key)
	}
	for i := 0; i < len(queue); i++ {
		item := queue[i]
		for _, e := range callers[item.slot] {
			if item.key >= len(e.call.Args) {
				reject(e.call, "missing retained pointer key argument")
				continue
			}
			add(e.table, e.call.Args[item.key])
		}
	}
	for _, fn := range checked {
		fact := pkg.OwnershipSummaries[fn]
		if len(fact.RetainedKeys) == 0 {
			continue
		}
		for _, keys := range fact.RetainedKeys {
			slices.Sort(keys)
		}
		if !validKeySummary(fn.Type(), &fact) {
			reject(fn, "invalid retained pointer key effects")
		}
	}
}

// Re-derive the relation after ordering. A local key must have a
// lifetime proof. A parameter retained in a caller's table must
// match an exported dependency.
func permitsKey(m *ir.Name, key ir.Node) bool {
	if !borrowedKey(m.Curfn, key) {
		return verifiedLocalKey(m.Curfn, m, key, true)
	}
	if m.Class == ir.PAUTO || ir.IsNil(key) {
		return true
	}
	i, j := rangeParam(m.Curfn, m), rangeParam(m.Curfn, key)
	keys := typecheck.Target.OwnershipSummaries[m.Curfn].RetainedKeys[i]
	_, ok := slices.BinarySearch(keys, j)
	return j >= 0 && ok
}

// ValidMapWrite checks stores, deletion and clear after ordering.
// A nil operand means that the operation introduces no key.
func ValidMapWrite(m *ir.Name, key ir.Node) bool {
	if !m.Type().Key().IsPtr() {
		return true
	}
	if m.Class == ir.PPARAM {
		rows := typecheck.Target.OwnershipSummaries[m.Curfn].RetainedKeys
		if _, ok := rows[rangeParam(m.Curfn, m)]; !ok {
			return false
		}
	}
	if key == nil {
		return true
	}
	return ValidPointerMapKey(m.Curfn, m, key) && permitsKey(m, key.(*ir.ConvExpr).X)
}

func validRetainedArgs(call *ir.CallExpr, a ir.OwnershipMapArg) bool {
	if !a.Map.Type().Key().IsPtr() {
		return true
	}
	fact := typecheck.Target.OwnershipSummaries[a.Target.Func]
	if readsParam(fact.ReadOnly, a.Index) {
		return true
	}
	keys, ok := fact.RetainedKeys[a.Index]
	if !ok || !ValidMapWrite(a.Map, nil) {
		return false
	}
	for _, i := range keys {
		if i < 0 || i >= len(call.Args) || !permitsKey(a.Map, call.Args[i]) {
			return false
		}
	}
	return true
}
