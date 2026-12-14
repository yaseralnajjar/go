// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// A Linux page contains a bitmap in slot zero and 63 independent cells.
// Each occupied bit pins the mapping. Bit zero belongs either to the
// published spare or to the allocator that successfully withdrew it.
// No caller may read the bitmap without owning a bit.
const ownershipCellPage = 64 * unsafe.Sizeof(ownershipCell{})

// Acquire several pages in one syscall. Start each new page only when
// the current one fills. A page with any live bits keeps the entire
// mapping alive. Only the first page stores the live page count.
const ownershipCellPages = 16

type ownershipCellHeader struct {
	used  atomic.Uint64
	index int
	pages atomic.Int32
}

var ownershipSpare atomic.UnsafePointer

//go:nosplit
func ownershipClaimCell() unsafe.Pointer {
	page := ownershipSpare.Load()
	slot := uint(1)
	if page == nil || !ownershipSpare.CompareAndSwapNoWB(page, nil) {
		page = ownershipMap(ownershipCellPages * ownershipCellPage)
		h := (*ownershipCellHeader)(page)
		h.pages.Store(1)
		h.used.Store(3) // cache and first cell
	} else {
		h := (*ownershipCellHeader)(page)
		slot = ownershipClaim(&h.used, ^uint64(1))
		if slot == 64 {
			// Transfer the cache bit to a fresh page. Pin the new
			// page before dropping our reference to the previous one.
			if h.index >= ownershipCellPages-1 {
				ownershipFatal()
			}
			base := unsafe.Add(page, -h.index*int(ownershipCellPage))
			(*ownershipCellHeader)(base).pages.Add(1)
			next := add(page, ownershipCellPage)
			fresh := (*ownershipCellHeader)(next)
			fresh.index = h.index + 1
			fresh.used.Store(3)
			ownershipRetireCell(page, 1)
			page = next
			slot = 1
		}
	}
	p := add(page, uintptr(slot)*unsafe.Sizeof(ownershipCell{}))
	*(*ownershipCell)(p) = ownershipCell{}
	h := (*ownershipCellHeader)(page)
	// A full page is retired by the last owner. Losing a publication
	// race is also harmless: the page still belongs to its live cells.
	if h.index == ownershipCellPages-1 && h.used.Load() == ^uint64(0) || !ownershipSpare.CompareAndSwapNoWB(nil, page) {
		ownershipRetireCell(page, 1)
	}
	return p
}

//go:nosplit
func ownershipRetireCell(page unsafe.Pointer, bit uint64) {
	h := (*ownershipCellHeader)(page)
	used := &h.used
	for {
		old := used.Load()
		if old&bit == 0 {
			ownershipFatal()
		}
		next := old &^ bit
		if !used.CompareAndSwap(old, next) {
			continue
		}
		if next == 0 {
			base := unsafe.Add(page, -h.index*int(ownershipCellPage))
			if (*ownershipCellHeader)(base).pages.Add(-1) == 0 {
				ownershipUnmap(uintptr(base), ownershipCellPages*ownershipCellPage)
			}
			return
		}
		// After giving up our slot only the address may be compared.
		// A successful withdrawal transfers bit zero, even if the same
		// address now holds a different page. Recheck its current mask
		// before unmapping. Otherwise the claimant owns that decision.
		if next != 1 || !ownershipSpare.CompareAndSwapNoWB(page, nil) {
			return
		}
		bit = 1
	}
}
