// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi"
	"internal/runtime/atomic"
	"internal/runtime/gc"
	"internal/runtime/sys"
	"unsafe"
)

// Each set bit denotes a slot with one owner. The owner may transfer the
// allocation to another worker before release. Slot contents never hold Go
// pointers, and the pool backing arrays have fixed addresses.
type ownershipCell [8]uint64

var ownershipCells [64]ownershipCell
var ownershipUsed uint64

// Two page slots allow a caller to keep one medium object live while a
// callee repeatedly acquires and releases another. Overflow uses mmap.
type ownershipPage [512]uint64

var ownershipPages [2]ownershipPage
var ownershipPagesUsed uint64

// ownershipClaim returns a slot in mask, or 64 if all such slots are in use.
// Only the successful claimant can access the payload until release.
//
//go:nosplit
func ownershipClaim(used *uint64, mask uint64) uint {
	for {
		old := atomic.Load64(used)
		free := mask &^ old
		if free == 0 {
			return 64
		}
		bit := free & -free
		if atomic.Cas64(used, old, old|bit) {
			return uint(sys.TrailingZeros64(bit))
		}
	}
}

//go:nosplit
func ownershipAlloc(size uintptr) unsafe.Pointer {
	switch {
	case size == 0:
		ownershipFatal()
	case size <= unsafe.Sizeof(ownershipCell{}):
		const mask = 1<<len(ownershipCells) - 1
		if slot := ownershipClaim(&ownershipUsed, mask); slot < uint(len(ownershipCells)) {
			cell := &ownershipCells[slot]
			if raceenabled {
				raceacquire(unsafe.Pointer(cell))
				racewriterangepc(unsafe.Pointer(cell), unsafe.Sizeof(*cell), sys.GetCallerPC(), abi.FuncPCABIInternal(ownershipAlloc))
			}
			*cell = ownershipCell{}
			return unsafe.Pointer(cell)
		}
	case size <= unsafe.Sizeof(ownershipPage{}):
		const mask = 1<<len(ownershipPages) - 1
		if slot := ownershipClaim(&ownershipPagesUsed, mask); slot < uint(len(ownershipPages)) {
			page := &ownershipPages[slot]
			if raceenabled {
				raceacquire(unsafe.Pointer(page))
				racewriterangepc(unsafe.Pointer(page), unsafe.Sizeof(*page), sys.GetCallerPC(), abi.FuncPCABIInternal(ownershipAlloc))
			}
			*page = ownershipPage{}
			return unsafe.Pointer(page)
		}
	}
	return ownershipMap(size)
}

//go:nosplit
func ownershipFree(ptr unsafe.Pointer, size uintptr) {
	const cellSize = unsafe.Sizeof(ownershipCell{})
	const pageSize = unsafe.Sizeof(ownershipPage{})
	if ptr == nil || size == 0 {
		ownershipFatal()
	}
	// Clearing the bit publishes the slot for reuse. Do not access the
	// payload after that point. The compiler supplies the original base
	// and size and prevents releasing a previous owner after slot reuse.
	if off := uintptr(ptr) - uintptr(unsafe.Pointer(&ownershipCells[0])); off < unsafe.Sizeof(ownershipCells) {
		bit := uint64(1) << (off / cellSize)
		if off%cellSize != 0 || size > cellSize {
			ownershipFatal()
		}
		ownershipRelease(&ownershipUsed, ptr, bit)
		return
	}
	if off := uintptr(ptr) - uintptr(unsafe.Pointer(&ownershipPages[0])); off < unsafe.Sizeof(ownershipPages) {
		bit := uint64(1) << (off / pageSize)
		if off%pageSize != 0 || size <= cellSize || size > pageSize {
			ownershipFatal()
		}
		ownershipRelease(&ownershipPagesUsed, ptr, bit)
		return
	}
	ownershipUnmap(ptr, size)
}

// The race detector cannot observe runtime atomic operations. Describe the
// handoff on this particular slot before it becomes available to a claimant.
//
//go:nosplit
func ownershipRelease(used *uint64, ptr unsafe.Pointer, bit uint64) {
	if raceenabled {
		racerelease(ptr)
	}
	if atomic.And64(used, ^bit)&bit == 0 {
		ownershipFatal()
	}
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
