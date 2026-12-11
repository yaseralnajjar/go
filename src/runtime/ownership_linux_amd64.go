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

// A single reusable page avoids a map/unmap pair for serial medium-sized
// allocations. Concurrently live owners beyond this slot get private mappings.
var ownershipPage [512]uint64
var ownershipPageUsed bool

//go:nosplit
func ownershipAlloc(size uintptr) unsafe.Pointer {
	if size > unsafe.Sizeof(ownershipCell{}) {
		if size <= unsafe.Sizeof(ownershipPage) && !ownershipPageUsed {
			ownershipPageUsed = true
			ownershipPage = [512]uint64{}
			return unsafe.Pointer(&ownershipPage)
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
		if ptr == unsafe.Pointer(&ownershipPage) {
			if !ownershipPageUsed {
				ownershipFatal()
			}
			ownershipPageUsed = false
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
