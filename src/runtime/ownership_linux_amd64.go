// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/gc"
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

// ownershipSliceStorage records the allocation to release when a checked
// slice grows again or leaves scope. Stack backing arrays have no entry.
// The compiler constructs the matching two-word record in the owner's frame.
type ownershipSliceStorage struct {
	base  *notInHeap
	bytes uintptr
}

//go:nosplit
func ownershipGrowSlice(old unsafe.Pointer, newLen, oldCap, num int, width uintptr, storage *ownershipSliceStorage) slice {
	if num <= 0 || newLen < num || newLen-num > oldCap || newLen <= oldCap ||
		width == 0 || width > 8 || width&(width-1) != 0 {
		ownershipFatal()
	}
	shift := uint(sys.TrailingZeros64(uint64(width))) & 63
	capacity := uintptr(nextslicecap(newLen, oldCap))
	if capacity > maxAlloc>>shift {
		ownershipFatal()
	}
	size := capacity << shift
	// Match roundupsize for pointer-free elements. Iterating the small
	// size classes keeps the freestanding entry independent of bounds panics.
	if size <= maxSmallSize-gc.MallocHeaderSize {
		for _, class := range &gc.SizeClassToSize {
			if uintptr(class) >= size {
				size = uintptr(class)
				break
			}
		}
	} else {
		size = alignUp(size, pageSize)
	}
	if size > maxAlloc || storage.base != nil && (unsafe.Pointer(storage.base) != old || storage.bytes != uintptr(oldCap)<<shift) {
		ownershipFatal()
	}

	// An allocation larger than a pool page always has a private mapping.
	// All operands have been evaluated and no borrow survives this append,
	// so Linux may relocate it. On failure the old mapping is still valid.
	if storage.bytes > unsafe.Sizeof(ownershipPage{}) {
		if p := ownershipResize(old, storage.bytes, size); p != nil {
			storage.base = (*notInHeap)(p)
			storage.bytes = size
			return slice{p, newLen, int(size >> shift)}
		}
	}

	p := ownershipAlloc(size)
	if oldLen := newLen - num; oldLen != 0 {
		memmove(p, old, uintptr(oldLen)<<shift)
	}
	if storage.base != nil {
		ownershipFree(unsafe.Pointer(storage.base), storage.bytes)
	}
	storage.base = (*notInHeap)(p)
	storage.bytes = size
	return slice{p, newLen, int(size >> shift)}
}

//go:noescape
func ownershipResize(ptr unsafe.Pointer, oldSize, newSize uintptr) unsafe.Pointer
