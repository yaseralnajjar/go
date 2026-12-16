// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"internal/runtime/sys"
	"unsafe"
)

// Each worker keeps the same address from launch until its final join.
// The G, its sudog and a suspended selection can all be linked into
// queues. Growing a slice by copying those records would invalidate them.
type ownershipWorker struct {
	g
	box       ownershipMailbox
	wait      ownershipWaitNode
	selection ownershipSelection
	limit     uintptr
	entry     int
	compute   bool
	lastChild uint32 // last source ordinal launched by this worker
	timer     uint32 // one cell in the scheduler's timer heap, independent of this worker
}

const ownershipWorkerBytes = unsafe.Sizeof(ownershipWorker{})
const _ = uint64(1<<48 - ownershipabi.MaxWorkerID*ownershipWorkerBytes)

// The first group is static. A subsequent block starting at slot 2^k
// contains 2^k slots. The high bit of a slot selects its block. The primary M
// publishes new blocks before dispatch and never relocates earlier ones.
var ownershipWorkerG [ownershipabi.InlineWorkers]ownershipWorker
var ownershipWorkerBlocks [32]*ownershipWorker

//go:nosplit
//go:noinline
func ownershipGrowWorkers(slot uint64) {
	if slot < ownershipabi.InlineWorkers || slot >= ownershipabi.MaxWorkerID || slot&(slot-1) != 0 {
		ownershipFatal()
	}
	k := uint(sys.Len64(slot)-1) & 31
	if ownershipWorkerBlocks[k] != nil {
		ownershipFatal()
	}
	ownershipWorkerBlocks[k] = (*ownershipWorker)(ownershipAlloc(uintptr(slot) * ownershipWorkerBytes))
}

//go:nosplit
//go:noinline
func ownershipWorkerAt(slot uint64) *ownershipWorker {
	if slot < ownershipabi.InlineWorkers {
		return &ownershipWorkerG[slot&ownershipWorkerMask]
	}
	k := uint(sys.Len64(slot)-1) & 31
	block := ownershipWorkerBlocks[k]
	if slot >= ownershipabi.MaxWorkerID || block == nil {
		ownershipFatal()
	}
	index := slot - (uint64(1) << k)
	return (*ownershipWorker)(add(unsafe.Pointer(block), uintptr(index)*ownershipWorkerBytes))
}

// Check a dequeued sudog by address before following any of its links.
// Only overflow waiters require a search, at most one block per bit.
//
//go:nosplit
//go:noinline
func ownershipWaitOwner(node *sudog) *ownershipWorker {
	base := &ownershipWorkerG[0]
	width := uintptr(ownershipabi.InlineWorkers)
	for k := uint(sys.Len64(ownershipabi.InlineWorkers) - 1); ; k++ {
		offset := uintptr(unsafe.Pointer(node)) - uintptr(unsafe.Pointer(&base.wait.link))
		if offset < width*ownershipWorkerBytes && offset%ownershipWorkerBytes == 0 {
			return (*ownershipWorker)(add(unsafe.Pointer(base), offset))
		}
		if k >= 31 {
			ownershipFatal()
		}
		base = ownershipWorkerBlocks[k&31]
		if base == nil {
			ownershipFatal()
		}
		width = 1 << k
	}
}

//go:nosplit
//go:noinline
func ownershipReleaseWorkers() {
	// Avoid copying the entire directory onto the scheduler stack.
	for k, block := range &ownershipWorkerBlocks {
		if block != nil {
			ownershipWorkerBlocks[k] = nil
			ownershipFree(unsafe.Pointer(block), ownershipWorkerBytes<<k)
		}
	}
}

// The child reads the same immutable capture record as its parent.
// Join parallel work before touching the worker directory. Yield after
// publication so the scheduler sees the new slot before the parent can
// retire, even if the launch is its last statement.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSpawnChild(tag, ordinal int) bool {
	if ownershipBatchActive {
		ownershipPark(_Grunnable)
		if ownershipBatchActive || ownershipOnHelper() {
			ownershipFatal()
		}
	}
	gp := getg()
	w := ownershipWorkerAt(gp.goid - 1)
	// Low bits identify the immutable capture. High bits select
	// a statically verified child target. A second launch of the
	// same target gets a new slot with the same dispatch entry.
	// Untaken arms leave gaps. The compiler counts all arms and
	// verifies that no path can repeat a site or go backwards.
	record := w.entry % ownershipabi.ChildOffset
	if gp != &w.g || w.entry < 1 || w.entry > ownershipabi.MaxWorkerEntry ||
		record < 1 || record > ownershipabi.MaxWorkerID || tag < 1 || tag >= ownershipabi.MaxWorkerID ||
		ordinal <= int(w.lastChild) || ordinal >= ownershipabi.MaxWorkerID {
		ownershipFatal()
	}
	w.lastChild = uint32(ordinal)
	ownershipSpawn(false, tag*ownershipabi.ChildOffset+record)
	return ownershipCompute()
}
