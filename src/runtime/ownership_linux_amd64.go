// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/sys"
	"unsafe"
)

// Only the freestanding, single-threaded entry can reach this allocator.
// Each set bit denotes one live owner. Freed slots need no tracing and the
// unused backing store is bounded regardless of the number of allocations.
type ownershipCell [8]uint64

var ownershipCells [64]ownershipCell
var ownershipUsed uint64

// Two page slots allow a caller to keep one medium object live while a
// callee repeatedly acquires and releases another. Overflow uses mmap.
type ownershipPage [512]uint64

var ownershipPages [2]ownershipPage
var ownershipPagesUsed uint64

//go:nosplit
func ownershipAlloc(size uintptr) unsafe.Pointer {
	if size > unsafe.Sizeof(ownershipCell{}) {
		const pageMask = 1<<len(ownershipPages) - 1
		if free := pageMask &^ ownershipPagesUsed; size <= unsafe.Sizeof(ownershipPage{}) && free != 0 {
			slot := sys.TrailingZeros64(free) & (len(ownershipPages) - 1)
			ownershipPagesUsed |= uint64(1) << slot
			page := &ownershipPages[slot]
			*page = ownershipPage{}
			return unsafe.Pointer(page)
		}
		return ownershipMap(size)
	}
	if ^ownershipUsed == 0 {
		return ownershipMap(size)
	}
	slot := uint(sys.TrailingZeros64(^ownershipUsed)) & 63
	ownershipUsed |= uint64(1) << slot
	cell := &ownershipCells[slot]
	*cell = ownershipCell{}
	return unsafe.Pointer(cell)
}

//go:nosplit
func ownershipFree(ptr unsafe.Pointer, size uintptr) {
	offset := uintptr(ptr) - uintptr(unsafe.Pointer(&ownershipCells[0]))
	if offset >= unsafe.Sizeof(ownershipCells) {
		pageOffset := uintptr(ptr) - uintptr(unsafe.Pointer(&ownershipPages[0]))
		if pageOffset < unsafe.Sizeof(ownershipPages) {
			pageSize := unsafe.Sizeof(ownershipPage{})
			mask := uint64(1) << (pageOffset / pageSize)
			if pageOffset%pageSize != 0 || ownershipPagesUsed&mask == 0 {
				ownershipFatal()
			}
			ownershipPagesUsed &^= mask
			return
		}
		ownershipUnmap(ptr, size)
		return
	}
	cellSize := unsafe.Sizeof(ownershipCell{})
	mask := uint64(1) << (offset / cellSize)
	if offset%cellSize != 0 || ownershipUsed&mask == 0 {
		ownershipFatal()
	}
	ownershipUsed &^= mask
}

func ownershipMap(size uintptr) unsafe.Pointer

//go:noescape
func ownershipUnmap(ptr unsafe.Pointer, size uintptr)

func ownershipFatal()
