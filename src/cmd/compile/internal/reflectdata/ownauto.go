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
// not cut off from the server's. But if the others need no more than one family for
// themselves, they can be in both. See ownchildren.go.
//
//   - A field of type *U in T is a path if U refers back to T directly, by pointers and
//     structures.
//   - A field of an interface or function type is a weak path. It only counts if the
//     object that it refers to is an anchor or in a family already. A buffer for a file
//     is no member then, but one for a connection is.
//   - So is a field of type *U if U can be a member and T is no anchor, or only one because
//     a U can wrap a T, as a reader can wrap any other.
//   - So is a field of type *U if U is the parent of T.
//   - So is a pointer to something that is no structure, such as an *error. Most likely it
//     is a part of an object, but which one can only be seen at run time.
//   - A closure can refer to a variable that has the closure, or an object that has it. The
//     pointer in the closure and that in the variable are weak paths. The variable is an
//     anchor, unless it has a pointer to a structure.
//   - An array or a map is a container if its elements have functions or interfaces, or are
//     those of a tree, or children.
//   - The type any says nothing about the object behind it, and a pointer in an anchor can
//     lead to a part of it as well as to its owner. Such fields are spare paths. They only
//     count if a store has closed a cycle through them. So a value in a context is freed
//     with the request that it refers to, but a server does not own all contexts that have
//     it as a value.
//
// T is an anchor if a T can be in a cycle with other objects, as far as its type tells. For
// that, an interface refers to all types that implement it, except in T itself: a T can
// wrap another T. A container in T can also lead back to it, but this only makes T an anchor
// if it has no functions and interfaces. An object can be in two families only, so it is
// better if there are not too many of them.
//
// Whatever this finds, no object is freed too early.

// typePaths are the paths of an object of some type.
type typePaths struct {
	strong, weak []int64 // offsets of the slots
	spare        []int64 // of those that are only paths if a store closes a ring
	anchor       bool
	late         bool // one of the weak ones can be set after the birth of the object
	parent       bool // it has a collection of its children, see ownchildren.go
	child        bool // it is a child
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
		p.weak, p.anchor, p.late = []int64{off}, !t.IsPtr() || isTimer(t), true
		return p
	}
	if !t.IsStruct() || !t.HasPointers() {
		return p
	}
	p.anchor = isAnchor(t, byInterface)
	owns := isAnchor(t, notWrapped)
	parent := parentOf(t)
	p.child, p.parent = parent != nil, isParent(t)
	pointerFields(t, 0, func(f *types.Type, off int64) {
		switch {
		case !f.IsPtr():
			if f.IsInterface() {
				off += int64(types.PtrSize)
			}
			p.weak = append(p.weak, off)
			p.late = true
		case refersTo(f.Elem(), t, directly):
			p.strong = append(p.strong, off)
		case p.child && types.Identical(f.Elem(), parent):
			p.weak = append(p.weak, off)
			p.late = true
		case canJoin(f.Elem()) && owns:
			p.spare = append(p.spare, off)
		case canJoin(f.Elem()):
			// Such as a session with the request that has it in its context. In each ring, one
			// of the pointers is stored after the birth of its object.
			p.weak = append(p.weak, off)
			p.late = true
		}
	})
	partPointers(t, 0, func(off int64) {
		p.weak = append(p.weak, off)
		p.late = p.late || base.Flag.N != 0
	})
	p.spare = emptyInterfaces(t, 0, p.spare)
	return p
}

// emptyInterfaces adds the offsets of the pointers in the empty interfaces of t to list.
func emptyInterfaces(t *types.Type, start int64, list []int64) []int64 {
	for _, f := range t.Fields() {
		if f.Type.IsStruct() {
			list = emptyInterfaces(f.Type, start+f.Offset, list)
		} else if f.Type.IsEmptyInterface() {
			list = append(list, start+f.Offset+int64(types.PtrSize))
		}
	}
	return list
}

// partPointers calls do for the offsets of the pointers in t that most likely refer to a
// part of an object, because the type behind them is no structure. Those to variables in a
// closure are not among them, see pointerFields.
func partPointers(t *types.Type, start int64, do func(off int64)) {
	for _, f := range t.Fields() {
		if f.Type.IsStruct() {
			partPointers(f.Type, start+f.Offset, do)
		} else if f.Type.IsPtr() && !f.Type.Elem().IsStruct() {
			if _, ok := isVariable(f.Type.Elem()); !ok || !isClosure(t) {
				do(start + f.Offset)
			}
		}
	}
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
		return 0, canJoin(t.Elem()) || isTimer(t)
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
		can = can || !f.IsPtr() || refersTo(f.Elem(), t, directly)
	})
	return can || isAnchor(t, byInterface)
}

func isAnchor(t *types.Type, how reference) (anchor bool) {
	joins := isClosure(t)
	pointerFields(t, 0, func(f *types.Type, off int64) {
		joins = joins || !f.IsPtr()
		anchor = anchor || f.Kind() == types.TFUNC && !isClosure(t) || isTimer(f) || f.IsPtr() && refersTo(f.Elem(), t, how)
	})
	return anchor || !joins && reaches(t, false, func(u *types.Type) bool {
		return u.IsSlice() && isOwnerElem(u.Elem()) || u.IsMap() && (isOwnerElem(u.Key()) || isOwnerElem(u.Elem()))
	})
}

// isOwnerElem reports whether arrays of values of type t are containers that can lead back to
// any object that has them.
func isOwnerElem(t *types.Type) bool { return hasOwner(t) || isTreeElem(t) }

// isTimer reports whether t is *time.Timer. A timer can have a function that refers to the
// object that has the timer, but its declaration does not show that.
func isTimer(t *types.Type) bool {
	if !t.IsPtr() || t.Elem().Sym() == nil {
		return false
	}
	sym := t.Elem().Sym()
	return sym.Name == "Timer" && sym.Pkg.Path == "time"
}

// isTreeElem reports whether an array of values of type t can be a part of a tree. Then an
// object behind a pointer in t refers directly to one of the same type, such as its parent,
// and to one that has such an array.
func isTreeElem(t *types.Type) bool {
	isArray := func(u *types.Type) bool {
		for u.IsArray() {
			u = u.Elem()
		}
		return types.Identical(u, t)
	}
	hasArray := func(u *types.Type) bool {
		return u.IsSlice() && isArray(u.Elem()) || u.IsMap() && (isArray(u.Key()) || isArray(u.Elem())) ||
			u.IsPtr() && u.Elem().IsArray() && isArray(u.Elem())
	}
	return reaches(t, false, func(u *types.Type) bool {
		return u.IsPtr() && u.Elem().IsStruct() && refersTo(u.Elem(), u.Elem(), directly) && reaches(u.Elem(), true, hasArray)
	})
}

// hasOwner reports whether there is a function or an interface in t, which can refer to
// the owner of an array or a map with values of type t: a handler to its server, or an
// observer to what it observes.
func hasOwner(t *types.Type) bool {
	return reaches(t, false, func(u *types.Type) bool { return u.Kind() == types.TFUNC || isOwnerInterface(u) })
}

// isClosure reports whether t is the type of a closure with captured variables.
func isClosure(t *types.Type) bool {
	return t.Sym() == nil && t.NumFields() > 1 && t.Field(0).Sym.Name == "F" && t.Field(0).Type.IsUintptr()
}

// innerTypes returns t and the named types of the structures in t. A pointer to one of them
// can refer to an object of type t, such as that to the lock of a sync.Cond. If all is not
// set, types of other packages than that of t are left out. Many types have a sync.Cond, so
// a pointer to one does not say much.
func innerTypes(t *types.Type, all bool) []*types.Type {
	list := []*types.Type{t}
	pkg := func(t *types.Type) *types.Pkg {
		if t.Sym() == nil {
			return nil
		}
		return t.Sym().Pkg
	}
	home := pkg(t)
	var add func(t *types.Type)
	add = func(t *types.Type) {
		switch {
		case t.IsArray():
			add(t.Elem())
		case t.IsStruct():
			if t.Sym() != nil && !slices.Contains(list, t) && (all || home == nil || home == pkg(t)) {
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

// A reference says how an object of some type can refer to one of another type.
type reference int

const (
	directly    reference = iota // by a pointer
	byInterface                  // or by an interface that the other one, or a structure in it, implements
	notWrapped                   // the same, but not by one that both implement, such as readers that wrap others
)

// refersTo reports whether an object of type u can refer to one of type t.
func refersTo(u, t *types.Type, how reference) bool {
	implements := func(t, i *types.Type) bool {
		return t.Sym() != nil && !t.HasShape() && typecheck.Implements(types.NewPtr(t), i)
	}
	inner := innerTypes(t, how != directly)
	return reaches(u, true, func(v *types.Type) bool {
		switch {
		case v.IsPtr():
			return slices.ContainsFunc(inner, func(x *types.Type) bool { return types.Identical(v.Elem(), x) })
		case how != directly && isOwnerInterface(v):
			return slices.ContainsFunc(inner, func(x *types.Type) bool {
				return implements(x, v) && !(how == notWrapped && x == t && implements(u, v))
			})
		}
		return false
	})
}

// reaches reports whether is holds for t or the type of something in a t. If pointers is
// set, this includes the objects to which a t refers directly.
func reaches(t *types.Type, pointers bool, is func(*types.Type) bool) bool {
	return reachesPast(t, pointers, nil, is)
}

// reachesPast is reaches without what is behind pointers to objects of type past, unless that
// is nil.
func reachesPast(t *types.Type, pointers bool, past *types.Type, is func(*types.Type) bool) bool {
	seen := map[*types.Type]bool{}
	var find func(t *types.Type) bool
	find = func(t *types.Type) bool {
		if seen[t] {
			return false
		}
		seen[t] = true
		switch {
		case is(t):
			return true
		case t.IsPtr():
			return pointers && !(past != nil && types.Identical(t.Elem(), past)) && find(t.Elem())
		case t.IsStruct():
			return slices.ContainsFunc(t.Fields(), func(f *types.Field) bool { return find(f.Type) })
		case t.IsArray():
			return find(t.Elem())
		}
		return false
	}
	return find(t)
}
