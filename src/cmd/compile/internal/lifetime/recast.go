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
//   - If the function changes an operand, keeps it or returns it, the operand is
//     opened. The caller then shares the maps that the operand leads to. It does the
//     same with other storage if it may get that back, since that may be a map now.
//   - If it creates something else and returns it as a map or an interface, the
//     result has no plan.
//
// Storage that is too small for the header of a map cannot become one.
//
// Other storage has the same allocation whatever the program takes it for.

import (
	"slices"

	"cmd/compile/internal/reflectdata"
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

// returnsMap reports whether the function recasts, and may return storage of a
// site that is not a map as if it were one, by a result of type t.
func (v *solver) returnsMap(id siteID, t *types.Type) bool {
	return v.Recasts && !v.Sites[id].Type.IsMap() && v.canBecomeMap(v.info(v.young[id])) && (t.IsInterface() || t.IsMap())
}

// canBecomeMap reports whether storage that is not a map has room for the header of
// one. The type of a slice, and that of a function, does not tell how large the
// storage is.
func (v *solver) canBecomeMap(info *objectInfo) bool {
	if info.typ == nil {
		return true
	}
	whole := info.kind == objSlot || info.kind == objSite && v.Sites[info.site].Type.IsPtr()
	return hasPointers(info.typ) && !(whole && info.typ.Size() < reflectdata.MapType().Size())
}

// openInputs marks what a function that recasts has done something with.
func (v *solver) openInputs() {
	if !v.Recasts {
		return
	}
	for i := range v.effect.inputs {
		in := &v.effect.inputs[i]
		if in[0].used() || in[1].used() || v.effect.returns(i, 0) || v.effect.returns(i, 1) {
			in[0].opened, in[1].opened = true, true
		}
	}
}

// openAll is for a function of which nobody knows whether it recasts.
func (sum *summary) openAll() {
	for i := range sum.inputs {
		sum.inputs[i][0].opened, sum.inputs[i][1].opened = true, true
	}
}

// used reports whether the function writes to the storage or keeps it.
func (e *effect) used() bool { return e.written || e.causes != 0 || e.into|e.within != 0 }

// returns reports whether a result may lead to the storage of input i at the given
// level.
func (sum *summary) returns(i, level int) bool {
	bit := inputBit(int32(i))
	return slices.ContainsFunc(sum.results, func(r resultEffect) bool { return (r.inputs[level]|r.keeps.inputs[level])&bit != 0 })
}

// opens reports whether the function has opened an input.
func (sum *summary) opens() bool {
	return slices.ContainsFunc(sum.inputs, func(in inputEffect) bool { return in[0].opened || in[1].opened })
}

// open accounts for sum opening the storage at addrs, which is that of input i at
// the given level.
func (v *solver) open(s *state, sum *summary, i, level int, addrs setID) {
	e := &sum.inputs[i][level]
	kept := e.into|e.within != 0 || sum.returns(i, level)
	var list []wordAddr
	for _, a := range v.list(addrs) {
		info := v.info(objectOf(a))
		switch {
		case info.kind == objFunc || info.kind == objGlobal:
		case info.kind == objExternal:
			if info.input >= 0 {
				v.effect.at(*info).opened = true
			}
		case info.typ == nil, info.typ.IsMap(), kept && v.canBecomeMap(info):
			list = append(list, a)
		}
	}
	v.share(s, v.of(list...), causeRecast)
}
