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
// So nobody releases a map that such code can get. A map has its true type at first.
// A function recasts if it converts a pointer to or from unsafe.Pointer, and the type
// of what this refers to can lead to a map. See Graph.Recasts. Only such a function can
// take a map for something else at first, and its operands and results are the only way
// to others:
//
//   - A map that the function creates is shared from the start. An interface that it
//     gets from a call counts as a map, because it may have one in it. So does the
//     word that stands for all words of a large result.
//   - It opens all its operands, whatever it does with them. The analysis does not
//     describe the inside of a map, so it cannot see that a function only looks at
//     it. The caller then shares the maps that the operands lead to. It does the same
//     with all other storage that has pointers. That may be a map now, or the function
//     may have a pointer to it that is one to a map later.
//
// A function value or go:linkname can do the same without a conversion of the operands
// and results, if the caller and the function have different types for them. See
// solver.converted and linkedSummary.
//
// Something else that is taken for a map, such as a copy of a map's header, needs no
// rule. It may be released as a map, but the runtime only releases tables together
// with a header that it has made itself. Other storage has the same allocation whatever
// the program takes it for.

import (
	"slices"

	"cmd/compile/internal/ir"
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
	if v.Recasts && (site.Type.IsMap() || site.mixed || site.Kind == siteCall && site.Type.IsInterface()) {
		v.share(s, v.of(addrOf(v.young[id], 0)), causeRecast)
	}
}

// converted reports whether the current call takes fn for a function of another type,
// so that its summary is not about the operands and results of the call.
func (v *solver) converted(fn *ir.Func, lead int32) bool {
	call, ok := v.event.Node.(*ir.CallExpr)
	if !ok {
		return false // a go or defer statement, which only calls func()
	}
	differ := func(a, b []*types.Field) bool {
		return !slices.EqualFunc(a, b, func(p, q *types.Field) bool {
			return sameLayout(p.Type, q.Type, v.layouts) && !changesMap(p.Type, q.Type)
		})
	}
	params := fn.Type().RecvParams()
	if lead >= 0 {
		params = fn.Type().Params() // the caller does not know the receiver
	}
	sig := call.Fun.Type()
	return differ(sig.Params(), params) || differ(sig.Results(), fn.Type().Results())
}

// sameLayout reports whether values of both types have the same size, the same words of
// a layout at the same places, and numbers that can be addresses at the same places.
func sameLayout(t, u *types.Type, l *layouts) bool {
	if types.Identical(t, u) {
		return true
	}
	if t.Size() != u.Size() {
		return false
	}
	p, q := l.places(nil, t, 0, 0), l.places(nil, u, 0, 0)
	return len(p) <= maxWords && slices.Equal(p, q)
}

// A wordPlace is where a type has a pointer or a number that can be an address.
type wordPlace struct {
	off  int64
	word int32 // of the layout, or -1 for a number
}

// places adds the places in t, which is at off in a larger type and whose layout begins
// at word there, to list. If there are more than maxWords, some may be left out.
func (l *layouts) places(list []wordPlace, t *types.Type, off int64, word int32) []wordPlace {
	switch {
	case t.IsUintptr():
		return append(list, wordPlace{off, -1})
	case t.IsStruct():
		for _, f := range t.Fields() {
			list = l.places(list, f.Type, off+f.Offset, word)
			word += l.of(f.Type).len()
		}
	case t.IsArray():
		for i := range t.NumElem() {
			before := len(list)
			list = l.places(list, t.Elem(), off+i*t.Elem().Size(), word)
			if len(list) == before || len(list) > maxWords {
				break
			}
		}
	case t.IsInterface():
		return append(list, wordPlace{off + int64(types.PtrSize), word}) // behind the type
	case l.of(t).len() != 0:
		return append(list, wordPlace{off, word})
	}
	return list
}

// canBeMap reports whether an object may be a map, or have a pointer to one. Its type
// may be that of something else. But if a call returns new storage as something without
// pointers, that is no map: the function would have converted it, and so shared it.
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
