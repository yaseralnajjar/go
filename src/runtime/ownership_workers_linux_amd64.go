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
}

const ownershipWorkerBytes = unsafe.Sizeof(ownershipWorker{})
const _ = uint64(1<<48 - ownershipabi.MaxWorkerID*ownershipWorkerBytes)

// The first group is static. A subsequent block starting at slot 2^k
// contains 2^k slots. The high bit of a slot selects its block. Main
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
	for k, block := range ownershipWorkerBlocks {
		if block != nil {
			ownershipWorkerBlocks[k] = nil
			ownershipFree(unsafe.Pointer(block), ownershipWorkerBytes<<k)
		}
	}
}
