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
// initialized map. Nil arguments use a read-only zero descriptor.
type ownershipIntMap struct {
	base     *notInHeap
	used     uintptr
	capacity uintptr
}

type ownershipIntMapEntry struct{ key, value uint64 }

const (
	ownershipMapSmall      = 8
	ownershipMapPairSize   = 2 * unsafe.Sizeof(ownershipMapNode{})
	ownershipMapBucketSize = unsafe.Sizeof(uintptr(0))
)

// Capacity determines the representation even when deletion empties the map.
// A large map reserves one header, 2*capacity-1 nodes and capacity roots.
//
//go:nosplit
func ownershipIntMapBytes(capacity uintptr) uintptr {
	if capacity <= ownershipMapSmall {
		return capacity * unsafe.Sizeof(ownershipIntMapEntry{})
	}
	return capacity * (ownershipMapPairSize + ownershipMapBucketSize)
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
type ownershipMapTree struct{ capacity, free, next uintptr }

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

// The SplitMix64 finalizer is a permutation: each right-xor shift is
// invertible, as is each multiplication by an odd integer. Thus equality
// of mixed words is equality of keys, including signed and named integers.
//
//go:nosplit
func ownershipIntMapMix(x uint64) uint64 {
	x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
	x = (x ^ x>>27) * 0x94d049bb133111eb
	return x ^ x>>31
}

//go:nosplit
func (t *ownershipMapTree) bucketAt(i uintptr) *uintptr {
	return (*uintptr)(unsafe.Add(unsafe.Pointer(t), t.capacity*ownershipMapPairSize+i*ownershipMapBucketSize))
}

//go:nosplit
func (t *ownershipMapTree) bucket(key uint64) *uintptr {
	// The first directory has sixteen roots and capacity is a power of two.
	return t.bucketAt(uintptr(key >> uint(64-sys.Len64(uint64(t.capacity-1)))))
}

//go:nosplit
func (t *ownershipMapTree) leaf(i uintptr, key uint64) uintptr {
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
	if i == 0 || i >= 2*t.capacity {
		ownershipFatal()
	}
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
func (t *ownershipMapTree) insert(link *uintptr, key, value uint64, candidate uintptr) {
	i := t.take()
	*t.node(i) = ownershipMapNode{lo: uintptr(key), hi: uintptr(value)}
	if candidate == 0 {
		*link = i
		return
	}
	mask := uint64(1) << uint(sys.Len64(key^uint64(t.node(candidate).lo))-1)
	for t.node(*link).mask > mask {
		link = t.node(*link).child(key)
	}
	b := t.take()
	n := t.node(b)
	*n = ownershipMapNode{lo: *link, hi: *link, mask: mask}
	*n.child(key) = i
	*link = b
}

// Increasing the prefix width by one splits each old bucket into two.
// When a branch tested that bit it is now redundant. Other subtrees stay
// intact; any leaf in such a subtree gives the shared prefix bit.
//
//go:nosplit
func (t *ownershipMapTree) split(old *ownershipMapTree) {
	bit := uint64(1) << uint(64-sys.Len64(uint64(t.capacity-1)))
	for i := uintptr(0); i < old.capacity; i++ {
		root := *old.bucketAt(i)
		if root == 0 {
			continue
		}
		n := t.node(root)
		if n.mask == bit {
			*t.bucketAt(2 * i), *t.bucketAt(2*i + 1) = n.lo, n.hi
			t.release(root)
			continue
		}
		for n.mask != 0 {
			n = t.node(n.lo)
		}
		bucket := 2 * i
		if uint64(n.lo)&bit != 0 {
			bucket++
		}
		*t.bucketAt(bucket) = root
	}
}

//go:nosplit
func (m *ownershipIntMap) grow() {
	const limit = maxAlloc / (ownershipMapPairSize + ownershipMapBucketSize)
	if m.capacity > limit/2 {
		ownershipFatal()
	}
	capacity := m.capacity * 2
	if capacity == 0 {
		capacity = 1
	}
	p := ownershipAlloc(ownershipIntMapBytes(capacity))
	old, size := m.base, ownershipIntMapBytes(m.capacity)
	switch {
	case m.capacity > ownershipMapSmall:
		memmove(p, unsafe.Pointer(old), m.capacity*ownershipMapPairSize)
		t := (*ownershipMapTree)(p)
		t.capacity = capacity
		t.split((*ownershipMapTree)(unsafe.Pointer(old)))
	case m.capacity == ownershipMapSmall:
		t := (*ownershipMapTree)(p)
		t.capacity, t.next = capacity, 1
		for i := uintptr(0); i < m.used; i++ {
			e := m.entry(i)
			key := ownershipIntMapMix(e.key)
			root := t.bucket(key)
			t.insert(root, key, e.value, t.leaf(*root, key))
		}
	case old != nil:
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
		key = ownershipIntMapMix(key)
		if i := t.leaf(*t.bucket(key), key); i != 0 {
			if n := t.node(i); uint64(n.lo) == key {
				return uint64(n.hi), true
			}
		}
	}
	return 0, false
}

//go:nosplit
func ownershipIntMapStore(m *ownershipIntMap, key, value uint64) {
	if m.capacity <= ownershipMapSmall {
		if i := m.find(key); i < m.used {
			m.entry(i).value = value
			return
		}
		if m.used == m.capacity {
			m.grow()
		}
		if m.capacity <= ownershipMapSmall {
			*m.entry(m.used) = ownershipIntMapEntry{key, value}
			m.used++
			return
		}
	}
	key = ownershipIntMapMix(key)
	t := (*ownershipMapTree)(unsafe.Pointer(m.base))
	root := t.bucket(key)
	candidate := t.leaf(*root, key)
	if candidate != 0 {
		if n := t.node(candidate); uint64(n.lo) == key {
			n.hi = uintptr(value)
			return
		}
	}
	if m.used == m.capacity {
		m.grow()
		t = (*ownershipMapTree)(unsafe.Pointer(m.base))
		root = t.bucket(key)
		candidate = t.leaf(*root, key)
	}
	t.insert(root, key, value, candidate)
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
	key = ownershipIntMapMix(key)
	link := t.bucket(key)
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
			leaf := *link
			*link = 0
			if m.used == 0 {
				t.free, t.next = 0, 1
			} else {
				t.release(leaf)
			}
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

// Reverse the shifts and multiply by the inverses modulo 2⁶⁴. Keeping
// only the mixed key saves one word per leaf on every non-iterating map.
//
//go:nosplit
func ownershipIntMapUnmix(x uint64) uint64 {
	x ^= x>>31 ^ x>>62
	x *= 0x319642b2d24d8ec3
	x ^= x>>27 ^ x>>54
	x *= 0x96de1b173f119089
	return x ^ x>>30 ^ x>>60
}

// The compiler calls Next at most m.used times with mutation excluded.
// Scan initialized nodes only. Branches and released slots have nonzero
// masks, so every live entry is visited once without walking the trees.
//
//go:nosplit
func ownershipIntMapNext(m *ownershipIntMap, cursor uintptr) (uintptr, uint64, uint64) {
	if m.capacity <= ownershipMapSmall {
		if cursor < m.used {
			e := m.entry(cursor)
			return cursor + 1, e.key, e.value
		}
	} else {
		t := (*ownershipMapTree)(unsafe.Pointer(m.base))
		for i := max(cursor, 1); i < t.next; i++ {
			n := t.node(i)
			if n.mask == 0 {
				return i + 1, ownershipIntMapUnmix(uint64(n.lo)), uint64(n.hi)
			}
		}
	}
	ownershipFatal()
	return 0, 0, 0
}

// Copy into an empty map can preserve the entire index. All edges,
// including the free list, use indices relative to the allocation.
// Limit the fast path to a table no larger than incremental insertion
// would need. A sparse source must not impose its capacity on dst.
//
//go:nosplit
//go:noinline
func ownershipIntMapCopy(dst, src *ownershipIntMap) {
	if src.used == 0 || dst == src {
		return
	}
	if dst.used == 0 && src.used > src.capacity/2 && (dst.capacity == 0 || dst.capacity == src.capacity) {
		size := ownershipIntMapBytes(src.capacity)
		base := dst.base
		if base == nil {
			base = (*notInHeap)(ownershipAlloc(size))
		}
		memmove(unsafe.Pointer(base), unsafe.Pointer(src.base), size)
		*dst = ownershipIntMap{base: base, used: src.used, capacity: src.capacity}
		return
	}
	var cursor uintptr
	for i := uintptr(0); i < src.used; i++ {
		next, key, value := ownershipIntMapNext(src, cursor)
		ownershipIntMapStore(dst, key, value)
		cursor = next
	}
}
