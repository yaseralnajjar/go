// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"encoding/binary"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A setID names an immutable set of integers in a setTable. Equal sets
// have equal names. The zero setID is not a set: it marks a word that
// still has its initial contents.
type setID int32

const (
	unset setID = iota
	empty
)

type setTable struct {
	sets   [][]int32 // sorted
	index  map[string]setID
	unions map[[2]setID]setID
	key    []byte
}

func newSetTable() *setTable {
	t := &setTable{sets: make([][]int32, 1), index: make(map[string]setID), unions: make(map[[2]setID]setID)}
	t.intern(nil)
	return t
}

// intern returns the name of the set with the given sorted elements.
func (t *setTable) intern(list []int32) setID {
	t.key = t.key[:0]
	for _, v := range list {
		t.key = binary.LittleEndian.AppendUint32(t.key, uint32(v))
	}
	if id, ok := t.index[string(t.key)]; ok {
		return id
	}
	id := setID(len(t.sets))
	t.sets = append(t.sets, slices.Clone(list))
	t.index[string(t.key)] = id
	return id
}

func (t *setTable) list(s setID) []int32 { return t.sets[s] }

func (t *setTable) of(list ...int32) setID {
	slices.Sort(list)
	return t.intern(slices.Compact(list))
}

func (t *setTable) union(a, b setID) setID {
	if a > b {
		a, b = b, a
	}
	if a == b || a <= empty {
		return b
	}
	k := [2]setID{a, b}
	u, ok := t.unions[k]
	if !ok {
		u = t.of(slices.Concat(t.sets[a], t.sets[b])...)
		t.unions[k] = u
	}
	return u
}

func (t *setTable) has(s setID, v int32) bool {
	_, ok := slices.BinarySearch(t.sets[s], v)
	return ok
}

func (t *setTable) without(s setID, v int32) setID {
	i, ok := slices.BinarySearch(t.sets[s], v)
	if !ok {
		return s
	}
	return t.intern(slices.Delete(slices.Clone(t.sets[s]), i, i+1))
}

// An object is storage that a word can refer to. One object may stand
// for many at run time.
type object int32

type objectKind uint8

const (
	objSlot     objectKind = iota // a slot of the frame
	objSite                       // storage created by this activation
	objInner                      // storage reachable only from a fresh call result
	objMade                       // storage created by a callee that has an outline
	objExternal                   // storage that existed before the call, or that a callee returned
	objGlobal                     // everything reachable from package-level variables
	objFunc                       // a function without captures
)

type objectInfo struct {
	kind  objectKind
	typ   *types.Type // of the storage, or nil if it is not known
	words *layout
	many  bool
	base  int32 // its first cell

	site siteID // for objSite, and for objSlot if the slot's address is taken
	// old marks the summary of all instances of a site but the latest.
	// An update cannot replace the contents of one of them, because it
	// is not known which.
	old bool

	fn    *ir.Func // for objFunc, and for closures and method values if it is known
	bound bool     // fn is a method, and the words are its receiver
	node  ir.Node  // for objMade, and in outlines: what created it

	// External storage is described by how the function reaches it: input
	// is a word of the function's inputs, or negative. Storage behind the
	// first few pointers is described separately, and the rest by one
	// object that refers to itself.
	input int32
	depth int32
}

const maxDepth = 2

// Storage that no input leads to, as far as the function knows.
const (
	otherInput    = -1 - iota // others have put a reference to it where it was found
	returnedInput             // a call returned it and did not say who owns it
)

// A wordAddr is the address of a word in an object. Its low byte is 0 if
// the offset is not known, and k+1 for the word at offset k.
type wordAddr = int32

func addrOf(o object, off int32) wordAddr { return int32(o)<<8 | (off + 1) }
func objectOf(a wordAddr) object          { return object(a >> 8) }
func offsetOf(a wordAddr) int32           { return a&0xff - 1 }

// Each word of an object has a cell. The cells of a state hold sets of
// addresses. A second table maps each site to the places that may be
// responsible for releasing its storage: cells, or one of these. Cells
// are numbered from firstCell, so that the numbers do not overlap.
const (
	notHeld    int32 = iota // not yet created, or released, or returned
	heldParked              // a hidden slot of the frame, released at exit or reuse
	heldFrame               // the frame itself, for a variable
	heldHeap                // another object
	firstCell
)

// A state describes memory at one point of the function.
type state struct {
	cells []setID // by cell
	held  []setID // by object, for objects with a site; unset if never created

	// Addresses in shared may be used by anyone from now on. Addresses
	// in lent have been stored in external storage, where the caller or
	// anything the caller refers to may find them. Both sets are closed:
	// they include what the storage refers to in turn. Once somebody
	// else may have stored something in external storage, lent also has
	// the addresses that stand for storage of unknown origin.
	shared, lent setID
}

func (s *state) copy() *state {
	t := *s
	t.cells = slices.Clone(s.cells)
	t.held = slices.Clone(s.held)
	return &t
}

func (s *state) equal(t *state) bool {
	return s.shared == t.shared && s.lent == t.lent && slices.Equal(s.cells, t.cells) && slices.Equal(s.held, t.held)
}

func at(list []setID, i int32) setID {
	if int(i) < len(list) {
		return list[i]
	}
	return unset
}

func set(list *[]setID, i int32, v setID) {
	for int(i) >= len(*list) {
		*list = append(*list, unset)
	}
	(*list)[i] = v
}

// heap describes the objects of one function.
type heap struct {
	*Graph
	*setTable
	objects  []objectInfo
	owner    []object // by cell
	young    []object // by site
	older    []object // by site
	inner    map[siteID]object
	children map[[2]int32]object
	deep     map[int32]object
	funcs    map[*ir.Func]object
	views    map[object][]object // external storage of unknown type, if it has a certain type
	callees  map[madeKey]object
	typed    map[typedSet]setID // the results of escaped
	global   object
}

func newHeap(g *Graph) *heap {
	h := &heap{
		Graph:    g,
		setTable: newSetTable(),
		owner:    make([]object, firstCell),
		inner:    make(map[siteID]object),
		children: make(map[[2]int32]object),
		deep:     make(map[int32]object),
		funcs:    make(map[*ir.Func]object),
		views:    make(map[object][]object),
		callees:  make(map[madeKey]object),
		typed:    make(map[typedSet]setID),
	}
	// Slots come first, so that a slot and its object have one number.
	variables := make(map[siteID]object)
	for _, s := range g.Slots {
		info := objectInfo{kind: objSlot, words: s.words, site: s.variable}
		if s.Name != nil {
			info.typ = s.Name.Type()
		}
		o := h.add(info)
		if s.variable != noSite {
			variables[s.variable] = o
		}
	}
	for i, s := range g.Sites {
		info := objectInfo{kind: objSite, typ: storageType(s.Type), words: s.words, many: s.many, site: siteID(i), fn: s.fn, bound: s.Kind == siteMethodValue}
		if s.Kind == siteCall && mayBePart(s.Type) {
			info.typ, info.many = nil, true
			if info.words.len() == 0 {
				info.words = g.layouts.opaque
			}
		}
		if s.Kind == siteVariable {
			h.young = append(h.young, variables[siteID(i)])
		} else {
			h.young = append(h.young, h.add(info))
		}
		info.old = true
		h.older = append(h.older, h.add(info))
	}
	h.global = h.add(objectInfo{kind: objGlobal, words: g.layouts.opaque, many: true, site: noSite})
	return h
}

func (h *heap) add(info objectInfo) object {
	o := object(len(h.objects))
	info.base = int32(len(h.owner))
	for range info.words.words {
		h.owner = append(h.owner, o)
	}
	h.objects = append(h.objects, info)
	return o
}

func (h *heap) info(o object) *objectInfo { return &h.objects[o] }

// external returns the object for storage that word k of external
// object o refers to on entry.
func (h *heap) external(o object, k int32) object {
	info := *h.info(o)
	if info.words.mixed {
		return h.deepest(info.input)
	}
	return h.reached([2]int32{int32(o), k}, info.words.words[k], info.input, info.depth+1)
}

func (h *heap) reached(key [2]int32, t *types.Type, input, depth int32) object {
	if depth >= maxDepth {
		return h.deepest(input)
	}
	c, ok := h.children[key]
	if !ok {
		words, many := h.layouts.pointee(t)
		c = h.add(objectInfo{kind: objExternal, typ: storageType(t), words: words, many: many, site: noSite, input: input, depth: depth})
		h.children[key] = c
	}
	return c
}

// deepest returns the object for all storage behind the pointers from
// an input that are not followed separately.
func (h *heap) deepest(input int32) object {
	o, ok := h.deep[input]
	if !ok {
		o = h.add(objectInfo{kind: objExternal, words: h.layouts.opaque, many: true, site: noSite, input: input, depth: maxDepth})
		h.deep[input] = o
	}
	return o
}

func (h *heap) function(fn *ir.Func) object {
	o, ok := h.funcs[fn]
	if !ok {
		o = h.add(objectInfo{kind: objFunc, words: new(layout), site: noSite, fn: fn})
		h.funcs[fn] = o
	}
	return o
}

// inside returns the object for what a fresh call result refers to.
func (h *heap) inside(site siteID) object {
	o, ok := h.inner[site]
	if !ok {
		o = h.add(objectInfo{kind: objInner, words: h.layouts.opaque, many: true, site: noSite})
		h.inner[site] = o
	}
	return o
}

// initial returns the contents of a cell that nothing has written.
func (h *heap) initial(cell int32) setID {
	o := h.owner[cell]
	switch info := h.info(o); info.kind {
	case objGlobal, objInner:
		return h.of(addrOf(o, unknownOffset))
	case objExternal:
		return h.of(addrOf(h.external(o, cell-info.base), 0))
	case objMade:
		return empty // the outline says what it contains
	}
	return empty
}

// get returns what the function itself knows about the contents of a cell.
// To find out what a load may return, use word.
func (h *heap) get(s *state, cell int32) setID {
	if v := at(s.cells, cell); v != unset {
		return v
	}
	return h.initial(cell)
}

// word returns what a cell may refer to, as a value of type t. It is the
// only way to read storage, because not only this function writes it.
//
//   - Storage that is shared may be written by anyone at any time.
//   - External objects may be the same, so what is stored in one may be
//     found in another, and also in storage lent to them. That is lent too.
//
// Races with other goroutines are not considered. For another goroutine to
// change external storage without one, this function has to call something
// or use a channel. Those steps add the unknown addresses to lent.
func (h *heap) word(s *state, cell int32, t *types.Type) setID {
	x := h.get(s, cell)
	o := h.owner[cell]
	shared := h.member(s.shared, o)
	switch kind := h.info(o).kind; {
	case kind == objGlobal:
		return x // it stands for everything
	case !shared && kind != objExternal && !h.member(s.lent, o):
		return x // nobody else knows it
	}
	x = h.union(x, h.escaped(s, t))
	if shared {
		x = h.union(x, h.unknown())
	}
	return x
}

// unknown returns the possible values of a word that code outside the
// analysis has set, except for escaped addresses.
func (h *heap) unknown() setID {
	return h.of(addrOf(h.global, unknownOffset), addrOf(h.deepest(otherInput), unknownOffset))
}

// escaped returns the shared and lent addresses that a word of type t
// can hold.
func (h *heap) escaped(s *state, t *types.Type) setID {
	all := h.union(s.shared, s.lent)
	if h.Untyped {
		return all
	}
	key := typedSet{all, t}
	x, ok := h.typed[key]
	if !ok {
		var list []int32
		for _, a := range h.list(all) {
			if canRefer(t, h.info(objectOf(a)).typ) {
				list = append(list, a)
			}
		}
		x = h.of(list...)
		h.typed[key] = x
	}
	return x
}

type typedSet struct {
	set setID
	typ *types.Type
}

// member reports whether a set of addresses has one in o.
func (h *heap) member(s setID, o object) bool {
	if s == unset {
		return false
	}
	list := h.list(s)
	i, _ := slices.BinarySearch(list, int32(o)<<8)
	return i < len(list) && objectOf(list[i]) == o
}

// join adds the possibilities of t to s and reports whether s changed.
func (h *heap) join(s, t *state) bool {
	changed := false
	merge := func(p *setID, v setID) {
		if v != *p {
			if u := h.union(*p, v); u != *p {
				*p = u
				changed = true
			}
		}
	}
	for i, v := range t.cells {
		cell := int32(i)
		old := at(s.cells, cell)
		if v == old {
			continue
		}
		if v == unset {
			v = h.initial(cell)
		}
		if old == unset {
			old = h.initial(cell)
		}
		if u := h.union(old, v); u != at(s.cells, cell) {
			set(&s.cells, cell, u)
			changed = true
		}
	}
	for i := len(t.cells); i < len(s.cells); i++ {
		if s.cells[i] != unset {
			merge(&s.cells[i], h.initial(int32(i)))
		}
	}
	absent := h.of(notHeld)
	for i := range max(len(s.held), len(t.held)) {
		a, b := at(s.held, int32(i)), at(t.held, int32(i))
		if a == b {
			continue
		}
		if a == unset {
			a = absent
		}
		if b == unset {
			b = absent
		}
		if u := h.union(a, b); u != at(s.held, int32(i)) {
			set(&s.held, int32(i), u)
			changed = true
		}
	}
	merge(&s.shared, t.shared)
	merge(&s.lent, t.lent)
	return changed
}
