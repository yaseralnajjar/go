// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package reflectdata

import (
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"slices"
)

// This file finds objects that have a collection of others, such as a room with a map of its
// players, each of which has a pointer to the room. The room is the parent, and the players
// are its children. Nothing in the room says to whom it belongs, but whoever has a player
// has the room. So the pointer to the parent is a path, and the room can be an anchor.
//
// An object can only be in two families: that of its parent, and one for the ring in which it
// is with its own timer, function or reader. So a type is only one of children if its objects
// do not need more. That is so if they are owners themselves: of parts that refer back to them
// and have functions or interfaces, or of others who come to them by an interface that they
// implement. A connection is in rings with all of its requests, and its server is not its
// parent. A player with a connection, a context and a function to leave is a child.

// childTypes has the result of parentOf for each type.
var childTypes = map[*types.Type]*types.Type{}

// parentOf returns the type of the parent of objects of type t, or nil if they are no children.
func parentOf(t *types.Type) *types.Type {
	p, ok := childTypes[t]
	if !ok {
		p = findParent(t, nil)
		childTypes[t] = p
	}
	return p
}

// findParent is parentOf for an object that the types in outer have in their collections.
func findParent(t *types.Type, outer []*types.Type) (parent *types.Type) {
	if !t.IsStruct() || t.Sym() == nil || slices.Contains(outer, t) {
		return nil
	}
	ok := true
	pointerFields(t, 0, func(f *types.Type, off int64) {
		switch {
		case !f.IsPtr():
		case types.Identical(f.Elem(), t):
			ok = false // lists of them can be cut off, and are rings of their own
		case collects(f.Elem(), t):
			ok = ok && (parent == nil || types.Identical(parent, f.Elem()))
			parent = f.Elem()
		}
	})
	if !ok || parent == nil {
		return nil
	}
	pointerFields(t, 0, func(f *types.Type, off int64) {
		if f.IsPtr() && types.Identical(f.Elem(), parent) {
			return
		}
		if f.IsPtr() && leadsPast(f.Elem(), t, parent) {
			ok = ok && isPartner(f.Elem(), t, parent)
		}
		ok = ok && !serves(t, f, parent)
	})
	collected(t, func(u *types.Type) {
		if ok && !types.Identical(u, t) && !types.Identical(u, parent) && leadsPast(u, t, parent) {
			p := findParent(u, append(slices.Clip(outer), t))
			ok = p != nil && types.Identical(p, t) && !hasRing(u, t)
		}
	})
	if !ok {
		return nil
	}
	return parent
}

// isParent reports whether objects of type t have a collection of their children.
func isParent(t *types.Type) (found bool) {
	collected(t, func(u *types.Type) {
		if !found {
			p := parentOf(u)
			found = p != nil && types.Identical(p, t)
		}
	})
	return found
}

// isChildElem reports whether an array of values of type t has pointers to children, or to
// other arrays or maps with them.
func isChildElem(t *types.Type) (found bool) {
	collectedIn(t, map[*types.Type]bool{}, func(u *types.Type) { found = found || parentOf(u) != nil })
	return found
}

// serves reports whether a value of type f, or an object to which it refers directly but not
// through one of type past, has an interface that t implements: a reader whose source is a t,
// for example. Others can come to a t by it. The methods of a shape are not known, so it could
// implement any of them.
func serves(t, f, past *types.Type) bool {
	return reachesPast(f, true, past, func(v *types.Type) bool {
		return isOwnerInterface(v) && (t.HasShape() || typecheck.Implements(types.NewPtr(t), v))
	})
}

// isPartner reports whether u, which refers to t, has nothing but such pointers.
func isPartner(u, t, parent *types.Type) bool {
	ok := true
	pointerFields(u, 0, func(f *types.Type, off int64) {
		ok = ok && f.IsPtr() && !isTimer(f) && (types.Identical(f.Elem(), t) || types.Identical(f.Elem(), parent) || !canHaveFamily(f.Elem()))
	})
	return ok
}

// hasRing reports whether an object of type u, whose parent is a t, can be in a ring without
// its parent.
func hasRing(u, t *types.Type) (found bool) {
	pointerFields(u, 0, func(f *types.Type, off int64) {
		found = found || !f.IsPtr() || isTimer(f) || !types.Identical(f.Elem(), t) && (canHaveFamily(f.Elem()) || leadsPast(f.Elem(), u, t))
	})
	collected(u, func(v *types.Type) { found = found || leadsPast(v, u, t) })
	return found
}

// canHaveFamily reports whether an object of type t, or one behind it, can be in a ring. It
// need not be exact, but must not miss any. Unlike canJoin, it does not depend on methods.
func canHaveFamily(t *types.Type) bool {
	return hasOwner(t) || leadsPast(t, t, nil) || reaches(t, true, func(u *types.Type) bool {
		switch {
		case u.Kind() == types.TFUNC, isOwnerInterface(u), isTimer(u):
			return true
		case u.IsSlice():
			return hasOwner(u.Elem()) || isTreeElem(u.Elem())
		case u.IsMap():
			return hasOwner(u.Key()) || hasOwner(u.Elem()) || isTreeElem(u.Key()) || isTreeElem(u.Elem())
		}
		return false
	})
}

// leadsPast reports whether an object of type u refers to one of type t directly, by pointers
// and structures, but not through one of type past, which can be nil.
func leadsPast(u, t, past *types.Type) bool {
	return reachesPast(u, true, past, func(v *types.Type) bool { return v.IsPtr() && types.Identical(v.Elem(), t) })
}

// collects reports whether p has a collection of pointers to objects of type t.
func collects(p, t *types.Type) (found bool) {
	if p.IsStruct() && !types.Identical(p, t) {
		collected(p, func(u *types.Type) { found = found || types.Identical(u, t) })
	}
	return found
}

// collected calls do for the types of the structures to which the slices, maps and arrays in
// an object of type t have pointers.
func collected(t *types.Type, do func(u *types.Type)) {
	if !t.IsStruct() {
		return
	}
	seen := map[*types.Type]bool{}
	reaches(t, false, func(u *types.Type) bool {
		switch {
		case u.IsSlice(), u.IsMap(), u.IsPtr() && u.Elem().IsArray():
			collectedIn(u, seen, do)
		case u.IsArray() && u.NumElem() > 0:
			collectedIn(u.Elem(), seen, do)
		}
		return false
	})
}

// collectedIn is collected for the elements of type t of a collection.
func collectedIn(t *types.Type, seen map[*types.Type]bool, do func(u *types.Type)) {
	reaches(t, false, func(u *types.Type) bool {
		if seen[u] {
			return false
		}
		switch {
		case u.IsSlice():
			seen[u] = true
			collectedIn(u.Elem(), seen, do)
		case u.IsMap():
			seen[u] = true
			collectedIn(u.Key(), seen, do)
			collectedIn(u.Elem(), seen, do)
		case u.IsPtr() && u.Elem().IsArray():
			seen[u] = true
			collectedIn(u.Elem().Elem(), seen, do)
		case u.IsPtr() && u.Elem().IsStruct():
			do(u.Elem())
		}
		return false
	})
}
