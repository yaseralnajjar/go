// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/sys"
	"unsafe"
)

// The compiler keeps one record per local make. A zero record is an empty
// initialized map. Nil maps and copies of the record are rejected in IR.
type ownershipIntMap struct {
	base     *notInHeap
	used     uintptr
	capacity uintptr
}

type ownershipIntMapEntry struct{ key, value uint64 }

const ownershipMapSmall = 8

// Capacity determines the representation even when deletion empties the map.
// For E entries the tree uses one header and at most 2*E-1 nodes of equal size.
//
//go:nosplit
func ownershipIntMapBytes(capacity uintptr) uintptr {
	if capacity <= ownershipMapSmall {
		return capacity * unsafe.Sizeof(ownershipIntMapEntry{})
	}
	return capacity * (2 * unsafe.Sizeof(ownershipMapNode{}))
}

//go:nosplit
func (m *ownershipIntMap) entry(i uintptr) *ownershipIntMapEntry {
	return (*ownershipIntMapEntry)(unsafe.Add(unsafe.Pointer(m.base), i*unsafe.Sizeof(ownershipIntMapEntry{})))
}

//go:nosplit
func (m *ownershipIntMap) find(key uint64) uintptr {
	for i := uintptr(0); i < m.used; i++ {
		if m.entry(i).key == key {
			return i
		}
	}
	return m.used
}

// Each branch tests the highest bit at which keys in its two subtrees differ.
// Masks strictly decrease on a path, so lookup takes at most 64 branches.
// Children and free slots are indices: copying the allocation preserves them.
type ownershipMapTree struct{ root, free, next uintptr }

type ownershipMapNode struct {
	lo, hi uintptr // children in a branch, key and value in a leaf
	mask   uint64  // zero for a leaf
}

//go:nosplit
func (t *ownershipMapTree) node(i uintptr) *ownershipMapNode {
	return (*ownershipMapNode)(unsafe.Add(unsafe.Pointer(t), i*unsafe.Sizeof(ownershipMapNode{})))
}

//go:nosplit
func (n *ownershipMapNode) child(key uint64) *uintptr {
	if key&n.mask != 0 {
		return &n.hi
	}
	return &n.lo
}

//go:nosplit
func (t *ownershipMapTree) leaf(key uint64) uintptr {
	i := t.root
	for i != 0 {
		n := t.node(i)
		if n.mask == 0 {
			break
		}
		i = *n.child(key)
	}
	return i
}

//go:nosplit
func (t *ownershipMapTree) take() uintptr {
	if i := t.free; i != 0 {
		t.free = t.node(i).lo
		return i
	}
	i := t.next
	t.next++
	return i
}

//go:nosplit
func (t *ownershipMapTree) release(i uintptr) {
	*t.node(i) = ownershipMapNode{lo: t.free, mask: ^uint64(0)}
	t.free = i
}

// insert adds an absent key. candidate is the leaf reached before insertion,
// or zero for an empty tree. The caller has reserved space for the new nodes.
//
//go:nosplit
func (t *ownershipMapTree) insert(key, value uint64, candidate uintptr) {
	i := t.take()
	*t.node(i) = ownershipMapNode{lo: uintptr(key), hi: uintptr(value)}
	if candidate == 0 {
		t.root = i
		return
	}
	mask := uint64(1) << uint(sys.Len64(key^uint64(t.node(candidate).lo))-1)
	link := &t.root
	for t.node(*link).mask > mask {
		link = t.node(*link).child(key)
	}
	b := t.take()
	n := t.node(b)
	*n = ownershipMapNode{lo: *link, hi: *link, mask: mask}
	*n.child(key) = i
	*link = b
}

//go:nosplit
func (m *ownershipIntMap) grow() {
	const limit = maxAlloc / (2 * unsafe.Sizeof(ownershipMapNode{}))
	if m.capacity > limit/2 {
		ownershipFatal()
	}
	capacity := m.capacity * 2
	if capacity == 0 {
		capacity = 1
	}
	p := ownershipAlloc(ownershipIntMapBytes(capacity))
	old, size := m.base, ownershipIntMapBytes(m.capacity)
	if m.capacity == ownershipMapSmall {
		t := (*ownershipMapTree)(p)
		t.next = 1
		for i := uintptr(0); i < m.used; i++ {
			e := m.entry(i)
			t.insert(e.key, e.value, t.leaf(e.key))
		}
	} else if old != nil {
		memmove(p, unsafe.Pointer(old), size)
	}
	m.base, m.capacity = (*notInHeap)(p), capacity
	if old != nil {
		ownershipFree(unsafe.Pointer(old), size)
	}
}

//go:nosplit
func ownershipIntMapLoad(m *ownershipIntMap, key uint64) (uint64, bool) {
	if m.capacity <= ownershipMapSmall {
		if i := m.find(key); i < m.used {
			return m.entry(i).value, true
		}
	} else {
		t := (*ownershipMapTree)(unsafe.Pointer(m.base))
		if i := t.leaf(key); i != 0 {
			if n := t.node(i); uint64(n.lo) == key {
				return uint64(n.hi), true
			}
		}
	}
	return 0, false
}

//go:nosplit
func ownershipIntMapStore(m *ownershipIntMap, key, value uint64) {
	var candidate uintptr
	if m.capacity <= ownershipMapSmall {
		if i := m.find(key); i < m.used {
			m.entry(i).value = value
			return
		}
	} else {
		t := (*ownershipMapTree)(unsafe.Pointer(m.base))
		candidate = t.leaf(key)
		if candidate != 0 {
			if n := t.node(candidate); uint64(n.lo) == key {
				n.hi = uintptr(value)
				return
			}
		}
	}
	if m.used == m.capacity {
		m.grow()
	}
	if m.capacity <= ownershipMapSmall {
		*m.entry(m.used) = ownershipIntMapEntry{key, value}
	} else {
		t := (*ownershipMapTree)(unsafe.Pointer(m.base))
		if candidate == 0 && m.used != 0 {
			// Promotion replaced the vector with a fresh tree.
			candidate = t.leaf(key)
		}
		t.insert(key, value, candidate)
	}
	m.used++
}

//go:nosplit
func ownershipIntMapDelete(m *ownershipIntMap, key uint64) {
	if m.capacity <= ownershipMapSmall {
		if i := m.find(key); i < m.used {
			m.used--
			*m.entry(i) = *m.entry(m.used)
		}
		return
	}
	t := (*ownershipMapTree)(unsafe.Pointer(m.base))
	link := &t.root
	var parent *uintptr
	for *link != 0 {
		n := t.node(*link)
		if n.mask != 0 {
			parent, link = link, n.child(key)
			continue
		}
		if uint64(n.lo) != key {
			return
		}
		m.used--
		if parent == nil {
			*t = ownershipMapTree{next: 1}
			return
		}
		branch, leaf := *parent, *link
		b := t.node(branch)
		sibling := b.lo
		if sibling == leaf {
			sibling = b.hi
		}
		*parent = sibling
		t.release(leaf)
		t.release(branch)
		return
	}
}

//go:nosplit
func ownershipIntMapClear(m *ownershipIntMap) {
	if m.base != nil {
		ownershipFree(unsafe.Pointer(m.base), ownershipIntMapBytes(m.capacity))
		*m = ownershipIntMap{}
	}
}
