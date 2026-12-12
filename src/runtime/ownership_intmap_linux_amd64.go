// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// The compiler keeps one record per local make. A zero record is an empty
// initialized map. Nil maps and copies of the record are rejected in IR.
type ownershipIntMap struct {
	base     *notInHeap
	used     uintptr
	capacity uintptr
}

type ownershipIntMapEntry struct{ key, value uint64 }

const ownershipIntMapEntrySize = unsafe.Sizeof(ownershipIntMapEntry{})

//go:nosplit
func (m *ownershipIntMap) entry(i uintptr) *ownershipIntMapEntry {
	return (*ownershipIntMapEntry)(unsafe.Add(unsafe.Pointer(m.base), i*ownershipIntMapEntrySize))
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

//go:nosplit
func ownershipIntMapLoad(m *ownershipIntMap, key uint64) (uint64, bool) {
	if i := m.find(key); i < m.used {
		return m.entry(i).value, true
	}
	return 0, false
}

//go:nosplit
func ownershipIntMapStore(m *ownershipIntMap, key, value uint64) {
	if i := m.find(key); i < m.used {
		m.entry(i).value = value
		return
	}
	if m.used == m.capacity {
		const limit = maxAlloc / ownershipIntMapEntrySize
		if m.capacity > limit/2 {
			ownershipFatal()
		}
		capacity := m.capacity * 2
		if capacity == 0 {
			capacity = 1
		}
		p := ownershipAlloc(capacity * ownershipIntMapEntrySize)
		if m.base != nil {
			size := m.capacity * ownershipIntMapEntrySize
			memmove(p, unsafe.Pointer(m.base), size)
			ownershipFree(unsafe.Pointer(m.base), size)
		}
		m.base = (*notInHeap)(p)
		m.capacity = capacity
	}
	*m.entry(m.used) = ownershipIntMapEntry{key, value}
	m.used++
}

//go:nosplit
func ownershipIntMapDelete(m *ownershipIntMap, key uint64) {
	if i := m.find(key); i < m.used {
		m.used--
		*m.entry(i) = *m.entry(m.used)
	}
}

//go:nosplit
func ownershipIntMapClear(m *ownershipIntMap) {
	if m.base != nil {
		ownershipFree(unsafe.Pointer(m.base), m.capacity*ownershipIntMapEntrySize)
		*m = ownershipIntMap{}
	}
}
