// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"slices"

	"cmd/compile/internal/types"
)

// A layout lists the words of a type that can refer to other storage: a
// pointer, map, channel, function, string, slice or interface is one
// word. Struct fields are listed in order. The elements of an array
// share the words of one element.
type layout struct {
	words []*types.Type

	// count has, for each word, how many words of the type it stands for:
	// the number of elements of the arrays around it. A store that writes
	// fewer cannot replace all of what the word held before.
	count []int64

	// mixed means that words[0] stands for every word of the type.
	// Offsets into a mixed layout carry no information.
	mixed bool
}

// maxWords bounds the words tracked separately in one object. The
// largest struct in net/http has fewer than half as many.
const maxWords = 64

func (l *layout) len() int32 { return int32(len(l.words)) }

// layouts computes and remembers the layout of each type.
type layouts struct {
	types  map[*types.Type]*layout
	maps   map[*types.Type]*layout
	opaque *layout // for storage of unknown type
}

func newLayouts() *layouts {
	return &layouts{
		types:  make(map[*types.Type]*layout),
		maps:   make(map[*types.Type]*layout),
		opaque: mixedLayout(),
	}
}

func mixedLayout() *layout {
	l := wordLayout(types.Types[types.TUNSAFEPTR])
	l.mixed = true
	return l
}

func wordLayout(t *types.Type) *layout {
	return &layout{words: []*types.Type{t}, count: []int64{1}}
}

// join returns the layout of the concatenation of its arguments.
func join(parts ...*layout) *layout {
	l := new(layout)
	for _, p := range parts {
		if p.mixed || len(l.words)+len(p.words) > maxWords {
			return mixedLayout()
		}
		l.words = append(l.words, p.words...)
		l.count = append(l.count, p.count...)
	}
	return l
}

// part returns the layout of n words of l from off on.
func (l *layout) part(off, n int32) *layout {
	if n == l.len() {
		return l
	}
	return &layout{words: l.words[off : off+n], count: l.count[off : off+n]}
}

// covers reports whether writing a value of layout l to the words of m
// from off on replaces all that these words stand for.
func (l *layout) covers(m *layout, off int32) bool {
	return !m.mixed && slices.Equal(l.count, m.count[off:off+l.len()])
}

// of returns the layout of a value of type t.
func (a *layouts) of(t *types.Type) *layout {
	if l := a.types[t]; l != nil {
		return l
	}
	l := new(layout)
	switch {
	case t.Kind() == types.TNIL || !hasPointers(t):
		// Nothing to track.
	case t.IsStruct():
		parts := make([]*layout, t.NumFields())
		for i, f := range t.Fields() {
			parts[i] = a.of(f.Type)
		}
		l = join(parts...)
	case t.IsArray():
		elem := a.of(t.Elem())
		l = &layout{words: elem.words, count: slices.Clone(elem.count), mixed: elem.mixed}
		for i := range l.count {
			l.count[i] *= t.NumElem()
		}
	default:
		l = wordLayout(t)
	}
	a.types[t] = l
	return l
}

// hasPointers reports whether a value of type t can refer to other storage. For
// t.HasPointers a pointer to a type that is not in the heap is a number. But the
// runtime keeps pointers to objects in such storage.
func hasPointers(t *types.Type) bool {
	switch {
	case t.IsPtr(), t.IsSlice():
		return true
	case t.IsStruct():
		return slices.ContainsFunc(t.Fields(), func(f *types.Field) bool { return hasPointers(f.Type) })
	case t.IsArray():
		return t.NumElem() != 0 && hasPointers(t.Elem())
	}
	return t.HasPointers()
}

// field returns the offset in words of field f of struct type t, or
// unknownOffset if the words of t are not tracked separately.
func (a *layouts) field(t *types.Type, f *types.Field) int32 {
	if a.of(t).mixed {
		return unknownOffset
	}
	off := int32(0)
	for _, g := range t.Fields() {
		if g == f || g.Sym == f.Sym && g.Offset == f.Offset {
			return off
		}
		off += a.of(g.Type).len()
	}
	return unknownOffset
}

// path describes word k of a value of type t by the selectors that lead
// to it.
func (a *layouts) path(t *types.Type, k int32) string {
	if t == nil || a.of(t).mixed {
		return ".*"
	}
	switch {
	case t.IsStruct():
		for _, f := range t.Fields() {
			n := a.of(f.Type).len()
			if k < n {
				return "." + f.Sym.Name + a.path(f.Type, k)
			}
			k -= n
		}
	case t.IsArray():
		return "[_]" + a.path(t.Elem(), k)
	}
	return ""
}

// pointee returns the layout of the storage that a word of type t refers
// to, and whether that storage has several elements sharing the words.
func (a *layouts) pointee(t *types.Type) (l *layout, many bool) {
	switch {
	case isPointerShape(t):
		return a.opaque, false
	case t.IsPtr():
		return a.of(t.Elem()), false
	case t.IsSlice(), t.IsChan():
		return a.of(t.Elem()), true
	case t.IsString():
		return new(layout), false
	case t.IsMap():
		return a.mapEntry(t), true
	}
	// The dynamic type of an interface, the captures of a function and
	// the target of an unsafe.Pointer are not known from the type.
	return a.opaque, false
}

// isPointerShape reports whether t stands for a type argument that is a
// pointer, of whatever type. All of these share the shape of *uint8.
func isPointerShape(t *types.Type) bool { return t.IsPtr() && t.IsShape() }

// mapEntry returns the layout of a map's key followed by its element.
func (a *layouts) mapEntry(t *types.Type) *layout {
	l := a.maps[t]
	if l == nil {
		l = join(a.of(t.Key()), a.of(t.Elem()))
		a.maps[t] = l
	}
	return l
}

// storageType returns the type of the storage that a word of type t
// refers to, or nil if t does not tell. For a slice or string it is the
// element type. A map, channel or function stands for itself.
func storageType(t *types.Type) *types.Type {
	switch {
	case isPointerShape(t):
		return nil
	case t.IsPtr(), t.IsSlice():
		return t.Elem()
	case t.IsString():
		return types.Types[types.TUINT8]
	case t.IsMap(), t.IsChan(), t.Kind() == types.TFUNC:
		return t
	}
	return nil
}

// mayBePart reports whether a word of type t can refer to a part of larger
// storage, such as a field of a struct or one of several elements. The
// larger storage may lead to that part, and to itself.
func mayBePart(t *types.Type) bool {
	return !t.IsString() && !t.IsMap() && !t.IsChan() && t.Kind() != types.TFUNC
}

// leadsNowhere reports whether a word of type t, such as a string, refers to
// storage without pointers.
func leadsNowhere(t *types.Type) bool {
	want := storageType(t)
	return want != nil && !hasPointers(want)
}

// canRefer reports whether a word of type t can refer to storage of the
// given type, which is nil if it is not known.
//
// A word that leads nowhere can refer to any storage. A function that uses
// package unsafe to return storage as bytes does not have to say so: see
// mayDisguise.
func canRefer(t, storage *types.Type) bool {
	return leadsNowhere(t) || holds(storage, storageType(t))
}

// holds reports whether storage of type outer can contain a value of
// type inner, so that a pointer to inner may point into it. Conversions
// can change the name of a type and the tags of its fields, turn a slice
// into a pointer to an array, and give a channel a direction.
func holds(outer, inner *types.Type) bool {
	if outer == nil || inner == nil || outer.HasShape() || inner.HasShape() ||
		types.IdenticalIgnoreTags(outer.Underlying(), inner.Underlying()) {
		return true
	}
	switch {
	case inner.IsArray():
		return holds(outer, inner.Elem())
	case inner.IsChan() && outer.IsChan():
		return types.IdenticalIgnoreTags(outer.Elem(), inner.Elem())
	}
	switch outer.Kind() {
	case types.TSTRUCT:
		for _, f := range outer.Fields() {
			if holds(f.Type, inner) {
				return true
			}
		}
	case types.TARRAY:
		return holds(outer.Elem(), inner)
	}
	return false
}
