// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && !goownership.claims

package maps

import (
	"internal/abi"
	"internal/goarch"
	"unsafe"
)

// ownheap reports whether the memory of a map has to be released. See
// runtime/ownheap.go.
//
// Release frees a map with all its memory. Nothing is freed before that. An
// iterator may still use what the map has replaced or dropped, and nobody knows
// whether there is one, because a loop can be left at any time. What such memory
// is used for instead, or how much of it there can be, depends on its kind:
//
//   - Tables, groups and directories wait in the attic when larger ones replace
//     them. Together they have fewer slots than the map has at the time, since
//     each step doubles the number: 8+16+...+512 < 1024, and a table of 1024 is
//     split into two of that size. The map never gives up capacity, so clearing
//     it does not lead to more.
//   - Keys and elements that are not stored in the groups, because they are
//     large, are used again for later entries. In a small map they stay in their
//     slot. Otherwise they are on a list of spares meanwhile. So there are as many
//     elements as the map ever had entries at the same time, and at most twice as
//     many keys. See keyMemory.
//
// Using a key again must not confuse an iterator that is still at a table that
// was replaced. See mayReturn.
//
// A range statement copies the key and the element at once. But a reflect.MapIter
// refers to them. If the program deletes the entry that it is at, and adds another
// one, its Key and Value methods can return the new one when the memory is outside
// of the groups. With a collector they return the deleted entry.
const ownheap = true

// A header is what newHeader allocates for a map that is not in a stack frame.
//
// Code that uses package unsafe can copy the Map, and take the copy for a map. Both
// have the same tables then. The compiler cannot always see that, and may release
// the copy like any other new storage. So only a header that the runtime has made
// counts as the owner of the tables. The number tells the two apart, because it
// depends on the address. It is no protection from code that writes the right number
// into a copy on purpose. Such code can write anything into the tables as well.
type header struct {
	Map
	number uintptr
}

func numberOf(m *Map) uintptr { return ^uintptr(unsafe.Pointer(m)) }

func newHeader() *Map {
	h := new(header)
	h.number = numberOf(&h.Map)
	return &h.Map
}

// OwnsTables reports whether m, which is at the start of an object of the given
// size, is from newHeader. It does so only once, for the release of m.
func OwnsTables(m *Map, size uintptr) bool {
	h := (*header)(unsafe.Pointer(m))
	if size < unsafe.Sizeof(*h) || h.number != numberOf(m) {
		return false
	}
	h.number = 0
	return true
}

// An attic has what a map with a directory does not use at present. It is
// behind the tables in the directory.
type attic struct {
	tables *linkedTable   // replaced tables, linked by next
	dir    unsafe.Pointer // replaced directory, whose attic has the one before that
	group  unsafe.Pointer // the only group from when the map was small
	spares *spares
}

// A linkedTable is what newTableHeader allocates.
type linkedTable struct {
	table
	next *linkedTable
}

// spares has memory for keys and elements that are not stored in the groups.
type spares struct {
	keys  []unsafe.Pointer
	elems []unsafe.Pointer
	clean int // number of keys at the front that have not been in use since the last Clear
}

//go:linkname free runtime.ownrelease
func free(p unsafe.Pointer)

// isObject reports whether p points to an object that free may free, and not
// into a stack frame.
//
//go:linkname isObject runtime.ownisobject
func isObject(p unsafe.Pointer) bool

func newTableHeader() *table { return &new(linkedTable).table }

// newDirectory returns a directory for n tables, with an empty attic.
func newDirectory(n int) []*table {
	return make([]*table, n, n+int(unsafe.Sizeof(attic{})/goarch.PtrSize))
}

// atticOf returns the attic of a directory with n tables.
func atticOf(dir unsafe.Pointer, n int) *attic {
	return (*attic)(unsafe.Pointer(uintptr(dir) + goarch.PtrSize*uintptr(n)))
}

// attic returns the attic of m, which must have a directory.
func (m *Map) attic() *attic { return atticOf(m.dirPtr, m.dirLen) }

// getSpares returns the spares of m, which must have a directory.
func getSpares(m *Map) *spares {
	a := m.attic()
	if a.spares == nil {
		a.spares = new(spares)
	}
	return a.spares
}

// push appends p to list. Unlike append, it frees the array that it replaces,
// which no iterator knows.
func push(list *[]unsafe.Pointer, p unsafe.Pointer) {
	if old := *list; len(old) == cap(old) {
		*list = make([]unsafe.Pointer, len(old), max(4, 2*len(old)))
		copy(*list, old)
		free(unsafe.Pointer(unsafe.SliceData(old)))
	}
	*list = append(*list, p)
}

// groupReplaced is called when a table has replaced the only group of a small
// map. The group may be in a stack frame, and move with it.
func groupReplaced(m *Map, g groupReference) {
	if isObject(g.data) {
		m.attic().group = g.data
	}
}

// tableReplaced is called when other tables have replaced t.
func tableReplaced(m *Map, t *table) {
	a := m.attic()
	l := (*linkedTable)(unsafe.Pointer(t))
	l.next = a.tables
	a.tables = l
}

// replaceDirectory is called before the directory of m becomes dir, which is
// from newDirectory and has twice the length.
func replaceDirectory(m *Map, dir []*table) {
	a := atticOf(unsafe.Pointer(&dir[0]), len(dir))
	*a = *m.attic()
	a.dir = m.dirPtr
}

// keyMemory returns memory for key, which is about to be added to m in the given
// slot.
//
// If a key is not equal to itself, an iterator at a table that was replaced
// cannot look it up, and returns it with the element next to it. So such a key
// must not get memory that a full slot of such a table may refer to. After a
// Clear, an iterator that has started before no longer does that, and one that
// starts later does not get to the tables from before. That leaves the memory
// that the map has not used for a key since then.
//
// If there is none, the memory of all other free keys was in use since the last
// Clear, by keys that can be found. The map allocates memory for those only when
// none is free. So there are at most as many as it had entries.
func keyMemory(typ *abi.MapType, m *Map, key, slot unsafe.Pointer) unsafe.Pointer {
	if p := *(*unsafe.Pointer)(slot); p != nil {
		return p
	}
	if m.dirLen != 0 && m.attic().spares != nil {
		s := m.attic().spares
		last := len(s.keys) - 1
		i := last
		if !typ.Key.Equal(key, key) {
			i = s.clean - 1
		}
		if i >= 0 {
			p := s.keys[i]
			s.keys[i] = s.keys[last]
			s.keys = s.keys[:last]
			s.clean = min(s.clean, i)
			return p
		}
	}
	return newobject(typ.Key)
}

// elemMemory returns zeroed memory for an element that is about to be added to m
// in the given slot.
func elemMemory(typ *abi.MapType, m *Map, slot unsafe.Pointer) unsafe.Pointer {
	p := *(*unsafe.Pointer)(slot)
	if p == nil && m.dirLen != 0 && m.attic().spares != nil {
		s := m.attic().spares
		if last := len(s.elems) - 1; last >= 0 {
			p = s.elems[last]
			s.elems = s.elems[:last]
		}
	}
	if p == nil {
		return newobject(typ.Elem)
	}
	typedmemclr(typ.Elem, p)
	return p
}

// dropKey is called when m, which has a directory, no longer uses the memory of
// a key at p.
func dropKey(m *Map, p unsafe.Pointer) { push(&getSpares(m).keys, p) }

// dropElem is like dropKey for an element.
func dropElem(m *Map, p unsafe.Pointer) { push(&getSpares(m).elems, p) }

// dropEntries is called for each table of m before Clear clears it.
func dropEntries(typ *abi.MapType, m *Map, t *table) {
	if !typ.IndirectKey() && !typ.IndirectElem() {
		return
	}
	for i := uint64(0); i <= t.groups.lengthMask; i++ {
		eachIndirect(typ, t.groups.group(typ, i),
			func(p unsafe.Pointer) { dropKey(m, p) },
			func(p unsafe.Pointer) { dropElem(m, p) })
	}
	s := getSpares(m)
	s.clean = len(s.keys)
}

// eachIndirect calls key and elem for the memory of the keys and elements that
// the slots of g point to.
func eachIndirect(typ *abi.MapType, g groupReference, key, elem func(unsafe.Pointer)) {
	for i := uintptr(0); i < abi.MapGroupSlots; i++ {
		if typ.IndirectKey() {
			if p := *(*unsafe.Pointer)(g.key(typ, i)); p != nil {
				key(p)
			}
		}
		if typ.IndirectElem() {
			if p := *(*unsafe.Pointer)(g.elem(typ, i)); p != nil {
				elem(p)
			}
		}
	}
}

// clearSlots clears the slots of the only group of a small map, except for
// pointers to the memory of keys and elements.
func clearSlots(typ *abi.MapType, g groupReference) {
	for i := uintptr(0); i < abi.MapGroupSlots; i++ {
		if !typ.IndirectKey() {
			typedmemclr(typ.Key, g.key(typ, i))
		}
		if !typ.IndirectElem() {
			typedmemclr(typ.Elem, g.elem(typ, i))
		}
	}
}

// mayReturn reports whether it, which is at a group or table that was replaced,
// may return an entry of the map. key is the key in the slot, and found is that
// of the entry that was found by looking it up.
//
// If keys are not stored in the slots, the one that the slot refers to may have
// been dropped, and even be that of a later entry by now. The iterator may skip
// that entry, but must not return it twice. As long as an entry exists, the
// memory of its key is the same. No two slots of the table refer to the same
// memory, so it is enough to skip an entry that has other memory, and one that
// the iterator gets to at another table.
func mayReturn(it *Iter, key, found unsafe.Pointer) bool {
	if !it.typ.IndirectKey() {
		return true
	}
	if key != found {
		return false
	}
	if it.dirIdx < 0 {
		return true // The map was small at Init. There is no other table.
	}
	// nextDirIdx skips the tables that have replaced it.tab.
	m := it.m
	first := (uint64(it.dirIdx) + it.dirOffset) & uint64(m.dirLen-1)
	entries := uint64(1) << (m.globalDepth - it.tab.localDepth)
	return uint64(m.directoryIndex(it.typ.Hasher(key, m.seed)))-first < entries
}

// Release frees the memory of a map, except for m itself. Nothing may use the
// map or an iterator of it any more. What the keys and elements refer to is not
// freed.
func Release(typ *abi.MapType, m *Map) {
	if m.dirLen < 0 {
		fatal("release of released map")
	}
	switch {
	case m.dirPtr == nil:
		// No group yet.
	case m.dirLen == 0:
		eachIndirect(typ, groupReference{data: m.dirPtr}, free, free)
		free(m.dirPtr)
	default:
		var last *table
		for i := range m.dirLen {
			t := m.directoryAt(uintptr(i))
			if t == last {
				continue
			}
			last = t
			if typ.IndirectKey() || typ.IndirectElem() {
				for j := uint64(0); j <= t.groups.lengthMask; j++ {
					eachIndirect(typ, t.groups.group(typ, j), free, free)
				}
			}
			free(t.groups.data)
			free(unsafe.Pointer(t))
		}
		a := *m.attic()
		for t := a.tables; t != nil; {
			next := t.next
			free(t.groups.data) // Other slots have the keys and elements, or did.
			free(unsafe.Pointer(t))
			t = next
		}
		for dir, n := a.dir, m.dirLen/2; dir != nil; n /= 2 {
			next := atticOf(dir, n).dir
			free(dir)
			dir = next
		}
		free(a.group)
		if s := a.spares; s != nil {
			for _, list := range [...][]unsafe.Pointer{s.keys, s.elems} {
				for _, p := range list {
					free(p)
				}
				free(unsafe.Pointer(unsafe.SliceData(list)))
			}
			free(unsafe.Pointer(s))
		}
		free(m.dirPtr)
	}
	*m = Map{dirLen: -1}
}
