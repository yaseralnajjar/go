// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package reflectdata

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/types"
	"hash/fnv"
	"slices"
	"strings"
)

// This file has what types say about families of objects. See ownfamily.go in package
// runtime.
//
// A path is a pointer in an object that says to which other object it belongs. The setting
// ownpaths says how paths are chosen: auto stands for the rule in ownauto.go, and none for
// no paths. For tests of the claim that any choice is safe, all stands for every field, and
// random with a number for some of them.
//
// A container is the array of a slice, the storage of a map, or a variable in the heap. It
// has no field that is a path, but any of its elements can be one. A single structure is no
// container; it has paths of its own.

const (
	maxOwnPathWord = 62 // paths are in the first words of an object

	// In the word that says which paths are weak. The runtime has the same constants.
	weakLate   = 1 << 62 // one of them can be set after the birth of the object
	weakAnchor = 1 << 63 // weak paths may lead to the object although it has no family

	tflagContainer = 1 << 6 // for elements of containers; see ownmalloc in package runtime
)

// HasOwnPaths reports whether there are paths at all.
func HasOwnPaths() bool {
	return base.Debug.OwnClaims != 0 && base.Debug.OwnPaths != "none"
}

// ownPathsByRule reports whether paths are chosen by the rule in ownauto.go.
func ownPathsByRule() bool {
	return base.Debug.OwnPaths == "" || base.Debug.OwnPaths == "auto"
}

// OwnPathsOf returns the offsets of the slots in an object of type t that are paths, and
// whether the objects are members of families from their birth. The bits in weak say which
// words have weak paths, or spare ones if they are not in offs, and the two flags what else
// the runtime has to know; see ownauto.go.
func OwnPathsOf(t *types.Type) (offs []int64, weak uint64, member bool) {
	if !HasOwnPaths() || !t.IsStruct() && IsContainerElem(t) {
		return nil, 0, false
	}
	var p *typePaths
	if ownPathsByRule() {
		p = pathsOf(t)
	} else {
		p = testPathsOf(t)
	}
	for _, off := range slices.Concat(p.strong, p.weak) {
		if off < maxOwnPathWord*int64(types.PtrSize) {
			offs = append(offs, off)
			if slices.Contains(p.weak, off) {
				weak |= 1 << (off / int64(types.PtrSize))
			}
		}
	}
	for _, off := range p.spare {
		if off < maxOwnPathWord*int64(types.PtrSize) {
			weak |= 1 << (off / int64(types.PtrSize))
		}
	}
	member = weak != 0 || len(offs) > 0
	if p.late {
		weak |= weakLate
	}
	if p.anchor || p.parent {
		weak |= weakAnchor
	}
	return offs, weak, member || p.anchor || p.parent
}

// IsContainerElem reports whether arrays of values of type t are containers.
func IsContainerElem(t *types.Type) bool {
	if !HasOwnPaths() || !t.HasPointers() {
		return false
	}
	switch {
	case t.IsArray():
		return IsContainerElem(t.Elem())
	case t.IsStruct() && t.StructType().Map != nil:
		m := t.StructType().Map
		return IsContainerElem(m.Key()) || IsContainerElem(m.Elem())
	case ownPathsByRule():
		return isOwnerElem(t) || isChildElem(t)
	case t.IsPtr():
		return isTestPath("[]*", t.Elem())
	case t.IsStruct() || t.IsInterface():
		return isTestPath("[]", t)
	}
	return false
}

// testPathsOf is pathsOf for the settings all and random.
func testPathsOf(t *types.Type) *typePaths {
	p := new(typePaths)
	if !t.IsStruct() {
		return p
	}
	var find func(t *types.Type, start int64)
	find = func(t *types.Type, start int64) {
		p.anchor = p.anchor || isTestPath("", t)
		for _, f := range t.Fields() {
			off := start + f.Offset
			switch {
			case f.Type.IsStruct():
				find(f.Type, off)
				continue
			case start == 0 && isClosure(t):
				if !f.Type.IsPtr() || !isTestPath("=", f.Type.Elem()) {
					continue
				}
			case !isTestPath(f.Sym.Name+" of ", t):
				continue
			case f.Type.IsInterface():
				off += int64(types.PtrSize)
			case !f.Type.IsPtr() && f.Type.Kind() != types.TFUNC:
				continue
			}
			p.strong = append(p.strong, off)
		}
	}
	find(t, 0)
	p.anchor = p.anchor || len(p.strong) > 0
	return p
}

// isTestPath reports whether the settings all and random choose something that has to do
// with t.
func isTestPath(what string, t *types.Type) bool {
	sym := t.Sym()
	if sym == nil || sym.Pkg == nil {
		return false
	}
	seed, random := strings.CutPrefix(base.Debug.OwnPaths, "random")
	if !random {
		return true
	}
	h := fnv.New32a()
	h.Write([]byte(seed + what + sym.Pkg.Path + "." + sym.Name))
	return h.Sum32()>>8&1 != 0
}
