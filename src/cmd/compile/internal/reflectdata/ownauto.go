// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package reflectdata

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"slices"
	"sync"
)

// This file finds paths by looking at types only. The result is the same in each package,
// because it depends on nothing but the declarations of the types.
//
// Two objects that refer to each other directly live and die together, such as a
// connection and its reader. If a slice, map or channel is between them, one has a
// collection of the others and lives longer than each of them, such as a server and its
// connections. They should not be in one family: it would keep all connections that were
// not cut off from the server's.
//
//   - A field of type *U in T is a path if U refers back to T directly, by pointers and
//     structures.
//   - A field of an interface or function type is a weak path. It only counts if the
//     object that it refers to is an anchor or in a family already. A buffer for a file
//     is no member then, but one for a connection is.
//   - So is a field of type *U if U can be a member and T is no anchor.
//   - A closure can refer to a variable that has the closure, or an object that has it. The
//     pointer in the closure and that in the variable are weak paths. The variable is an
//     anchor, unless it has a pointer to a structure.
//
// T is an anchor if a T can be in a cycle with other objects, as far as its type tells. For
// that, an interface refers to all types that implement it, except in T itself: a T can
// wrap another T.
//
// Whatever this finds, no object is freed too early.

// typePaths are the paths of an object of some type.
type typePaths struct {
	strong, weak []int64 // offsets of the slots
	anchor       bool
	late         bool // one of the weak ones can be set after the birth of the object
}

var autoPaths struct {
	sync.Mutex // the backend uses several goroutines
	m          map[*types.Type]*typePaths
}

// pathsOf returns the paths of an object of type t.
func pathsOf(t *types.Type) *typePaths {
	autoPaths.Lock()
	defer autoPaths.Unlock()
	if p := autoPaths.m[t]; p != nil {
		return p
	}
	p := new(typePaths)
	if autoPaths.m == nil {
		autoPaths.m = map[*types.Type]*typePaths{}
	}
	autoPaths.m[t] = p
	if off, ok := isVariable(t); ok {
		// If it has a pointer to a structure, a cycle goes through that.
		p.weak, p.anchor, p.late = []int64{off}, !t.IsPtr(), true
		return p
	}
	if !t.IsStruct() || !t.HasPointers() {
		return p
	}
	p.anchor = isAnchor(t)
	pointerFields(t, 0, func(f *types.Type, off int64) {
		switch {
		case !f.IsPtr():
			if f.IsInterface() {
				off += int64(types.PtrSize)
			}
			p.weak = append(p.weak, off)
			p.late = true
		case refersTo(f.Elem(), t, false):
			p.strong = append(p.strong, off)
		case !p.anchor && canJoin(f.Elem()):
			p.weak = append(p.weak, off)
			// Without optimization, an object joins before any of its fields is set.
			p.late = p.late || base.Flag.N != 0
		}
	})
	return p
}

// isVariable reports whether a variable of type t in the heap can be in a cycle with a
// function that refers to it, such as one that calls itself by its variable. If so, it
// returns the offset of the pointer in the variable.
func isVariable(t *types.Type) (off int64, ok bool) {
	switch {
	case t.Kind() == types.TFUNC:
		return 0, true
	case isOwnerInterface(t):
		return int64(types.PtrSize), true
	case t.IsPtr() && t.Elem().IsStruct():
		return 0, canJoin(t.Elem())
	}
	return 0, hasFuncs(t)
}

// hasFuncs reports whether t is a slice or a map of functions. Each of them can refer to
// the others by the slice or map.
func hasFuncs(t *types.Type) bool {
	return (t.IsSlice() || t.IsMap()) && t.Elem().Kind() == types.TFUNC
}

// pointerFields calls do for the fields of t and of the structures in t that can be paths,
// with their offsets.
func pointerFields(t *types.Type, start int64, do func(f *types.Type, off int64)) {
	for _, f := range t.Fields() {
		ok := false
		switch {
		case f.Type.IsStruct():
			pointerFields(f.Type, start+f.Offset, do)
		case f.Type.IsPtr() && f.Type.Elem().IsStruct(), f.Type.Kind() == types.TFUNC, isOwnerInterface(f.Type):
			ok = true
		case isClosure(t):
			ok = hasFuncs(f.Type)
			if f.Type.IsPtr() {
				_, ok = isVariable(f.Type.Elem())
			}
		}
		if ok {
			do(f.Type, start+f.Offset)
		}
	}
}

// isOwnerInterface reports whether t is an interface type that says something about the
// objects behind it. An error does not own anything.
func isOwnerInterface(t *types.Type) bool {
	return t.IsInterface() && !t.IsEmptyInterface() && t != types.ErrorType
}

// canJoin reports whether an object of type t can be a member because of its own type.
func canJoin(t *types.Type) (can bool) {
	if !t.IsStruct() {
		return true // a variable, see pointerFields
	}
	pointerFields(t, 0, func(f *types.Type, off int64) {
		can = can || !f.IsPtr() || refersTo(f.Elem(), t, false)
	})
	return can || isAnchor(t)
}

func isAnchor(t *types.Type) (anchor bool) {
	pointerFields(t, 0, func(f *types.Type, off int64) {
		anchor = anchor || f.Kind() == types.TFUNC && !isClosure(t) || f.IsPtr() && refersTo(f.Elem(), t, true)
	})
	return anchor
}

// isTreeElem reports whether an array of values of type t can be a part of a tree: the
// objects behind the pointers in t refer directly to objects of the same type.
func isTreeElem(t *types.Type) bool {
	switch {
	case t.IsPtr():
		return t.Elem().IsStruct() && refersTo(t.Elem(), t.Elem(), false)
	case t.IsStruct():
		return slices.ContainsFunc(t.Fields(), func(f *types.Field) bool { return isTreeElem(f.Type) })
	}
	return false
}

// isClosure reports whether t is the type of a closure with captured variables.
func isClosure(t *types.Type) bool {
	return t.Sym() == nil && t.NumFields() > 1 && t.Field(0).Sym.Name == "F" && t.Field(0).Type.IsUintptr()
}

// innerTypes returns t and the named types of the structures in t. A pointer to one of them
// can refer to an object of type t, such as that to the lock of a sync.Cond.
func innerTypes(t *types.Type) []*types.Type {
	list := []*types.Type{t}
	var add func(t *types.Type)
	add = func(t *types.Type) {
		switch {
		case t.IsArray():
			add(t.Elem())
		case t.IsStruct():
			if t.Sym() != nil && !slices.Contains(list, t) {
				list = append(list, t)
			}
			for _, f := range t.Fields() {
				add(f.Type)
			}
		}
	}
	add(t)
	return list
}

// refersTo reports whether an object of type u can refer to one of type t directly. If
// all is set, an interface refers to t if that, or a structure in it, implements it.
func refersTo(u, t *types.Type, all bool) bool {
	inner := innerTypes(t)
	seen := map[*types.Type]bool{}
	var refers func(u *types.Type) bool
	refers = func(u *types.Type) bool {
		if seen[u] {
			return false
		}
		seen[u] = true
		switch {
		case u.IsPtr():
			return slices.ContainsFunc(inner, func(t *types.Type) bool { return types.Identical(u.Elem(), t) }) || refers(u.Elem())
		case u.IsStruct():
			return slices.ContainsFunc(u.Fields(), func(f *types.Field) bool { return refers(f.Type) })
		case u.IsArray():
			return refers(u.Elem())
		case all && isOwnerInterface(u):
			return slices.ContainsFunc(inner, func(t *types.Type) bool {
				return t.Sym() != nil && !t.HasShape() && typecheck.Implements(types.NewPtr(t), u)
			})
		}
		return false
	}
	return refers(u)
}
