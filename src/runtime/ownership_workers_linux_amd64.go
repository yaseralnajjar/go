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
	file      *ownershipThread // scheduler only, until completion
	wait      ownershipWaitNode
	selection *ownershipSelection
	limit     uintptr
	entry     int
	compute   bool
	argc      uint8
	trimDelay uint16    // scheduler only, reset before reuse
	lastChild uint32    // last source ordinal launched by this worker
	timer     uint32    // one cell in the scheduler's timer heap, independent of this worker
	args      [2]uint64 // private scalar snapshots, immutable after launch
}

const ownershipWorkerBytes = unsafe.Sizeof(ownershipWorker{})

// Each block holds a dense array of workers followed by an equally
// long array of select records. Both arrays have a single lifetime.
// Most workers never park in select. Leave their large offer tables on
// untouched pages and keep the wait nodes close together.
const (
	ownershipSelectionBytes  = unsafe.Sizeof(ownershipSelection{})
	ownershipWorkerSlotBytes = ownershipWorkerBytes + ownershipSelectionBytes
	_                        = uint64(1<<48 - ownershipabi.MaxWorkerID*ownershipWorkerSlotBytes)
)

// The first group is static. A subsequent block starting at slot 2^k
// contains 2^k slots. The high bit of a slot selects its block. The primary M
// publishes new blocks before dispatch and never relocates earlier ones.
var ownershipWorkerG [ownershipabi.InlineWorkers]ownershipWorker
var ownershipWorkerSelections [ownershipabi.InlineWorkers]ownershipSelection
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
	ownershipWorkerBlocks[k] = (*ownershipWorker)(ownershipAlloc(uintptr(slot) * ownershipWorkerSlotBytes))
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

// The scheduler binds a record on first registration. The offset
// within the second array uses the same slot as ownershipWorkerAt.
//
//go:nosplit
//go:noinline
func ownershipSelectionAt(slot uint64) *ownershipSelection {
	if slot < ownershipabi.InlineWorkers {
		return &ownershipWorkerSelections[slot&ownershipWorkerMask]
	}
	k := uint(sys.Len64(slot)-1) & 31
	block := ownershipWorkerBlocks[k]
	if slot >= ownershipabi.MaxWorkerID || block == nil {
		ownershipFatal()
	}
	width := uintptr(1) << k
	index := uintptr(slot) - width
	offset := width*ownershipWorkerBytes + index*ownershipSelectionBytes
	return (*ownershipSelection)(add(unsafe.Pointer(block), offset))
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
			ownershipFree(unsafe.Pointer(block), ownershipWorkerSlotBytes<<k)
		}
	}
}

// Only the generated entry adapter reads a child snapshot. The slot stays
// attached to this G across suspension, stack growth and migration.
//
//go:nosplit
//go:noinline
func ownershipChildArg(i int) uint64 {
	gp := getg()
	w := ownershipWorkerAt(gp.goid - 1)
	if gp != &w.g || uint(i) >= uint(w.argc) || uint(i) >= uint(len(w.args)) {
		ownershipFatal()
	}
	return w.args[i&1]
}

// A child can reuse the original immutable record or take a private
// snapshot of the arguments evaluated by its immediate parent.
// Join parallel work before touching the worker directory. Normally
// the parent yields to publish the child. If the compiler proved that
// the parent returns immediately, its exit already enters the scheduler.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSpawnChild(tag, ordinal, count int, first, second uint64, terminal bool) bool {
	if uint(count) > 2 || count < 2 && second != 0 || count == 0 && first != 0 {
		ownershipFatal()
	}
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
	// Each iteration reserves a disjoint range of ordinals. Skipped
	// branches and short loops leave gaps in the increasing sequence.
	record := w.entry % ownershipabi.ChildOffset
	if gp != &w.g || w.entry < 1 || w.entry > ownershipabi.MaxWorkerEntry ||
		record < 1 || record > ownershipabi.MaxWorkerID || tag < 1 || tag >= ownershipabi.MaxWorkerID ||
		ordinal <= int(w.lastChild) || ordinal >= ownershipabi.MaxWorkerID {
		ownershipFatal()
	}
	w.lastChild = uint32(ordinal)
	slot := ownershipHandoff.requested
	ownershipSpawn(false, tag*ownershipabi.ChildOffset+record, 1)
	// The scheduler cannot dispatch this slot until we yield or return.
	// No pointer to a parent frame crosses this publication.
	if count != 0 {
		child := ownershipWorkerAt(slot)
		child.args[0], child.args[1] = first, second
		child.argc = uint8(count)
	}
	if terminal {
		return false
	}
	return ownershipCompute()
}
