// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// Keep the scalar tables pointer-free. Their values are one-based slot
// numbers, never pointer bits. Only private, non-nil allocations can
// enter the table. A plain lookup can borrow a slot only until a
// possible insertion. A borrow across growth first moves an inline
// value into its own allocation. Both forms have the same owner.
type ownershipPointerMap struct {
	index       ownershipIntMap // same layout for the string index
	slots       *notInHeap
	limit, free uintptr
}

type ownershipPointerSlot struct {
	owner *ownershipPayload
	word  uintptr // free list link if vacant, payload if inline
}

// A non-nil marker distinguishes inline payloads (including zero)
// from empty slots without a self-pointer to fix up after growth.
// Give the marker its own byte. A zero-sized global may share an
// address with another object, including a real allocation pool.
type ownershipPayload struct {
	notInHeap
	_ byte
}

var ownershipInline ownershipPayload

//go:nosplit
func (s *ownershipPointerSlot) load() unsafe.Pointer {
	if s.owner == &ownershipInline {
		return unsafe.Pointer(&s.word)
	}
	return unsafe.Pointer(s.owner)
}

//go:nosplit
func (s *ownershipPointerSlot) store(p unsafe.Pointer, size uintptr) {
	if size <= unsafe.Sizeof(s.word) {
		memmove(unsafe.Pointer(&s.word), p, size)
		s.owner = &ownershipInline
		ownershipFree(p, size)
	} else {
		*s = ownershipPointerSlot{owner: (*ownershipPayload)(p)}
	}
}

//go:nosplit
func (s *ownershipPointerSlot) release(size uintptr) {
	if s.owner != &ownershipInline {
		ownershipFree(unsafe.Pointer(s.owner), size)
	}
}

const ownershipSlotBytes = unsafe.Sizeof(ownershipPointerSlot{})

//go:nosplit
func (m *ownershipPointerMap) slot(id uintptr) *ownershipPointerSlot {
	if id == 0 || id > m.limit {
		ownershipFatal()
	}
	return (*ownershipPointerSlot)(unsafe.Add(unsafe.Pointer(m.slots), (id-1)*ownershipSlotBytes))
}

//go:nosplit
func (m *ownershipPointerMap) grow() {
	if m.index.used != m.limit || m.limit > maxAlloc/ownershipSlotBytes/2 {
		ownershipFatal()
	}
	limit := max(4, 2*m.limit)
	p := ownershipAlloc(limit * ownershipSlotBytes)
	if m.slots != nil {
		size := m.limit * ownershipSlotBytes
		memmove(p, unsafe.Pointer(m.slots), size)
		ownershipFree(unsafe.Pointer(m.slots), size)
	}
	old := m.limit
	m.slots, m.limit = (*notInHeap)(p), limit
	for i := limit; i > old; i-- {
		m.slot(i).word = m.free
		m.free = i
	}
}

//go:nosplit
func (m *ownershipPointerMap) insert(p unsafe.Pointer, size uintptr) uint64 {
	if m.free == 0 {
		m.grow()
	}
	id := m.free
	s := m.slot(id)
	if s.owner != nil || p == nil {
		ownershipFatal()
	}
	m.free = s.word
	s.store(p, size)
	return uint64(id)
}

//go:nosplit
func (m *ownershipPointerMap) replace(id uint64, p unsafe.Pointer, size uintptr) {
	s := m.slot(uintptr(id))
	if s.owner == nil || p == nil || s.load() == p {
		ownershipFatal()
	}
	s.release(size)
	s.store(p, size)
}

//go:nosplit
func (m *ownershipPointerMap) remove(id uint64, size uintptr) {
	s := m.slot(uintptr(id))
	s.release(size)
	*s = ownershipPointerSlot{word: m.free}
	m.free = uintptr(id)
}

// Release the occupied slots independently of probe or tree layout. The
// caller clears the index only after its cardinality has been checked.
//
//go:nosplit
func (m *ownershipPointerMap) clear(size uintptr) {
	var released uintptr
	for i := m.limit; i != 0; i-- {
		if s := m.slot(i); s.owner != nil {
			s.release(size)
			released++
		}
	}
	if released != m.index.used {
		ownershipFatal()
	}
	if m.slots != nil {
		ownershipFree(unsafe.Pointer(m.slots), m.limit*ownershipSlotBytes)
		m.slots, m.limit, m.free = nil, 0, 0
	}
}

// A slot address cannot survive growth. Promote an inline value only
// when a checked loan can cross an insertion at a different key. The
// ordinary replacement, deletion and clear paths release the allocation.
//
//go:nosplit
func (s *ownershipPointerSlot) pin(size uintptr) unsafe.Pointer {
	if s.owner == nil || size == 0 || size > unsafe.Sizeof(s.word) {
		ownershipFatal()
	}
	if s.owner == &ownershipInline {
		p := ownershipAlloc(size)
		memmove(p, unsafe.Pointer(&s.word), size)
		s.owner = (*ownershipPayload)(p)
		s.word = 0
	}
	return unsafe.Pointer(s.owner)
}

// Resolve a live slot from either a successful lookup or the current
// cursor. No slot address survives a mutation of the table.
//
//go:nosplit
func ownershipPointerMapValue(m *ownershipPointerMap, id uint64) unsafe.Pointer {
	p := m.slot(uintptr(id)).load()
	if p == nil {
		ownershipFatal()
	}
	return p
}

//go:nosplit
func ownershipIntPointerMapLoad(m *ownershipPointerMap, key uint64) unsafe.Pointer {
	if id, ok := ownershipIntMapLoad(&m.index, key); ok {
		return ownershipPointerMapValue(m, id)
	}
	return nil
}

//go:nosplit
func ownershipIntPointerMapPin(m *ownershipPointerMap, key uint64, size uintptr) unsafe.Pointer {
	if id, ok := ownershipIntMapLoad(&m.index, key); ok {
		return m.slot(uintptr(id)).pin(size)
	}
	return nil
}

//go:nosplit
func ownershipIntPointerMapStore(m *ownershipPointerMap, key uint64, p unsafe.Pointer, size uintptr) {
	if id, ok := ownershipIntMapLoad(&m.index, key); ok {
		m.replace(id, p, size)
		return
	}
	id := m.insert(p, size)
	ownershipIntMapStore(&m.index, key, id)
}

//go:nosplit
func ownershipIntPointerMapDelete(m *ownershipPointerMap, key uint64, size uintptr) {
	if id, ok := ownershipIntMapLoad(&m.index, key); ok {
		ownershipIntMapDelete(&m.index, key)
		m.remove(id, size)
	}
}

//go:nosplit
func ownershipIntPointerMapClear(m *ownershipPointerMap, size uintptr) {
	m.clear(size)
	ownershipIntMapClear(&m.index)
}

//go:nosplit
func ownershipStringPointerMapLoad(m *ownershipPointerMap, key string) unsafe.Pointer {
	if id, ok := ownershipStringMapLoad((*ownershipStringMap)(&m.index), key); ok {
		return ownershipPointerMapValue(m, id)
	}
	return nil
}

//go:nosplit
func ownershipStringPointerMapPin(m *ownershipPointerMap, key string, size uintptr) unsafe.Pointer {
	if id, ok := ownershipStringMapLoad((*ownershipStringMap)(&m.index), key); ok {
		return m.slot(uintptr(id)).pin(size)
	}
	return nil
}

//go:nosplit
func ownershipStringPointerMapStore(m *ownershipPointerMap, key string, p unsafe.Pointer, permanent bool, size uintptr) {
	if id, ok := ownershipStringMapLoad((*ownershipStringMap)(&m.index), key); ok {
		m.replace(id, p, size)
		return
	}
	id := m.insert(p, size)
	ownershipStringMapStore((*ownershipStringMap)(&m.index), key, id, permanent)
}

//go:nosplit
func ownershipStringPointerMapDelete(m *ownershipPointerMap, key string, size uintptr) {
	if id, ok := ownershipStringMapLoad((*ownershipStringMap)(&m.index), key); ok {
		ownershipStringMapDelete((*ownershipStringMap)(&m.index), key)
		m.remove(id, size)
	}
}

//go:nosplit
func ownershipStringPointerMapClear(m *ownershipPointerMap, size uintptr) {
	m.clear(size)
	ownershipStringMapClear((*ownershipStringMap)(&m.index))
}
