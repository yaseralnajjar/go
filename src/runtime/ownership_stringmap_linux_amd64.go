// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// Literal keys have program lifetime. Every other nonempty key is
// copied once on insertion. Equal-key updates keep the original storage.
// Growth and backward shift deletion move the entry, including its key.
type ownershipStringMap ownershipIntMap

type ownershipStringEntry struct {
	data  *notInHeap
	size  int    // negative for an owned copy, positive for program-lifetime bytes
	hash  uint64 // zero denotes an unused slot
	value uint64
}

const ownershipStringEntrySize = unsafe.Sizeof(ownershipStringEntry{})

//go:nosplit
func ownershipStringHash(key string) uint64 {
	// Mix whole words when possible. The last word can overlap the
	// preceding one, but every load is within the string. Include the
	// length to distinguish different placements of that overlap.
	const prime = 1099511628211
	h := uint64(14695981039346656037) ^ uint64(len(key))
	if len(key) < 8 {
		for i := 0; i < len(key); i++ {
			h = (h ^ uint64(key[i])) * prime
		}
	} else {
		// amd64 supports unaligned loads. Keep the nosplit call graph
		// independent of byteorder helpers even with inlining disabled.
		data := unsafe.Pointer(unsafe.StringData(key))
		last := len(key) - 8
		for i := 0; i < last; i += 8 {
			h = (h ^ *(*uint64)(unsafe.Add(data, i))) * prime
		}
		h ^= *(*uint64)(unsafe.Add(data, last))
	}
	h = ownershipIntMapMix(h)
	if h == 0 {
		return 1
	}
	return h
}

//go:nosplit
func (e *ownershipStringEntry) equal(key string) bool {
	if e.size != len(key) && e.size != -len(key) {
		return false
	}
	return len(key) == 0 || memequal(unsafe.Pointer(e.data), unsafe.Pointer(unsafe.StringData(key)), uintptr(len(key)))
}

//go:nosplit
func (m *ownershipStringMap) entry(i uintptr) *ownershipStringEntry {
	return (*ownershipStringEntry)(unsafe.Add(unsafe.Pointer(m.base), i*ownershipStringEntrySize))
}

// The capacity is a power of two and at least one quarter of the entries
// are empty. A lookup stops at the first hole in the probe sequence.
//
//go:nosplit
func (m *ownershipStringMap) find(key string, hash uint64) uintptr {
	mask := m.capacity - 1
	for i := uintptr(hash) & mask; ; i = (i + 1) & mask {
		e := m.entry(i)
		if e.hash == 0 || e.hash == hash && e.equal(key) {
			return i
		}
	}
}

//go:nosplit
func (m *ownershipStringMap) grow() {
	if m.capacity > maxAlloc/ownershipStringEntrySize/2 {
		ownershipFatal()
	}
	capacity := max(8, 2*m.capacity)
	base := ownershipAlloc(capacity * ownershipStringEntrySize)
	next := ownershipStringMap{(*notInHeap)(base), m.used, capacity}
	mask := capacity - 1
	for i := uintptr(0); i < m.capacity; i++ {
		e := m.entry(i)
		if e.hash == 0 {
			continue
		}
		j := uintptr(e.hash) & mask
		for next.entry(j).hash != 0 {
			j = (j + 1) & mask
		}
		*next.entry(j) = *e
	}
	if m.base != nil {
		ownershipFree(unsafe.Pointer(m.base), m.capacity*ownershipStringEntrySize)
	}
	*m = next
}

//go:nosplit
func ownershipStringMapLoad(m *ownershipStringMap, key string) (uint64, bool) {
	if m.used == 0 {
		return 0, false
	}
	e := m.entry(m.find(key, ownershipStringHash(key)))
	return e.value, e.hash != 0
}

//go:nosplit
func (m *ownershipStringMap) slot(key string, permanent bool) *ownershipStringEntry {
	hash := ownershipStringHash(key)
	if m.capacity == 0 {
		m.grow()
	}
	e := m.entry(m.find(key, hash))
	if e.hash != 0 {
		return e
	}
	if m.used >= m.capacity-m.capacity/4 {
		m.grow()
		e = m.entry(m.find(key, hash))
	}
	var data unsafe.Pointer
	size := len(key)
	if size != 0 {
		src := unsafe.Pointer(unsafe.StringData(key))
		if permanent {
			data = src
		} else {
			data = ownershipAlloc(uintptr(size))
			memmove(data, src, uintptr(size))
			size = -size
		}
	}
	*e = ownershipStringEntry{data: (*notInHeap)(data), size: size, hash: hash}
	m.used++
	return e
}

//go:nosplit
func ownershipStringMapStore(m *ownershipStringMap, key string, value uint64, permanent bool) {
	m.slot(key, permanent).value = value
}

//go:nosplit
func ownershipStringMapAdd(m *ownershipStringMap, key string, delta uint64, permanent bool) {
	m.slot(key, permanent).value += delta
}

//go:nosplit
func (e *ownershipStringEntry) dropKey() {
	if e.size < 0 {
		ownershipFree(unsafe.Pointer(e.data), uintptr(-e.size))
	}
}

// Delete closes the hole by moving only entries whose probe sequence
// crossed it. Compare distances modulo capacity to handle wraparound.
//
//go:nosplit
func ownershipStringMapDelete(m *ownershipStringMap, key string) {
	if m.used == 0 {
		return
	}
	hole := m.find(key, ownershipStringHash(key))
	if m.entry(hole).hash == 0 {
		return
	}
	m.entry(hole).dropKey()
	mask := m.capacity - 1
	for i := (hole + 1) & mask; ; i = (i + 1) & mask {
		e := m.entry(i)
		if e.hash == 0 {
			break
		}
		home := uintptr(e.hash) & mask
		if (hole-home)&mask < (i-home)&mask {
			*m.entry(hole) = *e
			hole = i
		}
	}
	*m.entry(hole) = ownershipStringEntry{}
	m.used--
}

//go:nosplit
func ownershipStringMapClear(m *ownershipStringMap) {
	if m.base != nil {
		for i := uintptr(0); i < m.capacity; i++ {
			m.entry(i).dropKey()
		}
		ownershipFree(unsafe.Pointer(m.base), m.capacity*ownershipStringEntrySize)
		*m = ownershipStringMap{}
	}
}

// The key borrows its bytes from the table for one iteration. The
// checker excludes mutation and retention for the duration of the loop.
//
//go:nosplit
func ownershipStringMapNext(m *ownershipStringMap, cursor uintptr) (uintptr, string, uint64) {
	for i := cursor; i < m.capacity; i++ {
		e := m.entry(i)
		if e.hash == 0 {
			continue
		}
		size := e.size
		if size < 0 {
			size = -size
		}
		s := stringStruct{unsafe.Pointer(e.data), size}
		return i + 1, *(*string)(unsafe.Pointer(&s)), e.value
	}
	ownershipFatal()
	return 0, "", 0
}
