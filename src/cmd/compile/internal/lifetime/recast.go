// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

// The tables of a map are storage of their own that no variable refers to. They are
// released with the map. That is right as long as only operations on the map use
// them. Package unsafe makes it possible to find them, to give them to another map,
// or to make a map from something else, in as many ways as there are to use the
// fields of the map's header.
//
// So nobody releases a map that such code can get. A function recasts if it converts
// a pointer to or from unsafe.Pointer, and the type of what this refers to can lead to
// a map. See Graph.Recasts. Only such a function can take a map for something else at
// first, and its operands and results are the only way to others:
//
//   - A map that the function creates is shared from the start. An interface that it
//     gets from a call counts as a map, because it may have one in it.
//   - It opens all its operands, whatever it does with them. The analysis does not
//     describe the inside of a map, so it cannot see that a function only looks at
//     it. The caller then shares the maps that the operands lead to. It does the same
//     with all other storage that has pointers. That may be a map now, or the function
//     may have a pointer to it that is one to a map later.
//   - If it creates something else and returns it as a map or an interface, the
//     result has no plan.
//
// In any function, new storage with pointers has no plan if it is returned as something
// without pointers, such as a string, or as a pointer to a part without any. So no map
// can hide there. This does not need package unsafe: &h.n is enough if h is a copy of
// the header of a map.
//
// Other storage has the same allocation whatever the program takes it for.

import (
	"slices"

	"cmd/compile/internal/types"
)

// leadsToMap reports whether a value of type t can be a map or lead to one, or to
// storage of which the type says nothing. If neither the old nor the new type of a
// pointer can, the conversion does not touch a map, unless another conversion has
// disguised that before.
func leadsToMap(t *types.Type) bool {
	seen := make(map[*types.Type]bool)
	var visit func(t *types.Type) bool
	visit = func(t *types.Type) bool {
		if seen[t] {
			return false
		}
		seen[t] = true
		switch {
		case isPointerShape(t):
			return true
		case t.IsPtr(), t.IsSlice(), t.IsArray(), t.IsChan():
			return visit(t.Elem())
		case t.IsStruct():
			return slices.ContainsFunc(t.Fields(), func(f *types.Field) bool { return visit(f.Type) })
		}
		return t.IsMap() || t.IsInterface() || t.IsUnsafePtr() || t.Kind() == types.TFUNC
	}
	return visit(t)
}

// changesMap reports whether a pointer or map may be taken for something else if a
// value of type from is used as one of type to.
func changesMap(from, to *types.Type) bool {
	return !types.Identical(from, to) && (leadsToMap(from) || leadsToMap(to))
}

// distrust shares new storage of a site if it may be a map and the function
// recasts.
func (v *solver) distrust(s *state, id siteID) {
	site := v.Sites[id]
	if v.Recasts && (site.Type.IsMap() || site.Kind == siteCall && site.Type.IsInterface()) {
		v.share(s, v.of(addrOf(v.young[id], 0)), causeRecast)
	}
}

// retypes reports whether the function may return storage of a site as something
// else, by a result of type t, so that the caller could take it for a new map, or for
// storage without pointers.
func (v *solver) retypes(id siteID, t *types.Type) bool {
	if v.Sites[id].Type.IsMap() || !v.canBeMap(v.info(v.young[id])) {
		return false
	}
	return v.Recasts && (t.IsInterface() || t.IsMap()) || leadsNowhere(t)
}

// canBeMap reports whether an object may be a map, or have a pointer to one. Its type
// may be that of something else. But if a call returns new storage as something without
// pointers, that has none. See retypes.
func (v *solver) canBeMap(info *objectInfo) bool {
	if info.kind == objSite && v.Sites[info.site].Kind == siteCall && leadsNowhere(v.Sites[info.site].Type) {
		return false
	}
	return info.typ == nil || hasPointers(info.typ)
}

// openAll marks all inputs as opened.
func (sum *summary) openAll() {
	for i := range sum.inputs {
		sum.inputs[i][0].opened, sum.inputs[i][1].opened = true, true
	}
}

// opens reports whether the function has opened an input.
func (sum *summary) opens() bool {
	return slices.ContainsFunc(sum.inputs, func(in inputEffect) bool { return in[0].opened || in[1].opened })
}

// open accounts for a callee opening storage that its inputs lead to.
func (v *solver) open(s *state, f *callee) {
	addrs := empty
	for i, in := range f.sum.inputs {
		if in[0].opened {
			addrs = v.union(addrs, f.vals[i])
		}
		if in[1].opened {
			addrs = v.union(addrs, f.deep[i])
		}
	}
	var list []wordAddr
	for _, a := range v.list(addrs) {
		info := v.info(objectOf(a))
		switch {
		case info.kind == objFunc || info.kind == objGlobal:
		case info.kind == objExternal:
			if info.input >= 0 {
				v.effect.at(*info).opened = true
			}
		case v.canBeMap(info):
			list = append(list, a)
		}
	}
	v.share(s, v.of(list...), causeRecast)
}
