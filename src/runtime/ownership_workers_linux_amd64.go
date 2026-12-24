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

// Each worker keeps the same address from launch through retirement.
// The G, its sudog and a suspended selection can all be linked into
// queues. Growing a slice by copying those records would invalidate them.
type ownershipWorker struct {
	g
	box         ownershipMailbox
	file        *ownershipThread // scheduler only, until completion
	wait        ownershipWaitNode
	selection   *ownershipSelection
	limit       uintptr
	entry       int
	argc        int
	extra       *ownershipArg // private overflow words, released by the scheduler
	compute     bool
	recurring   bool   // entered a loop containing child launches
	trimDelay   uint16 // scheduler only, reset before reuse
	nextSlot    uint32 // free list or pending launches, zero when published
	lastChild   uint32 // last source ordinal launched by this worker
	treeRoot    uint32 // root worker ID, zero for roots
	descendants uint32 // live descendants, high bit set while root waits
	timer       uint32 // one cell in the scheduler's timer heap, independent of this worker
	interest    ownershipInterest
	args        [2]uint64 // private scalar snapshots, immutable after launch
}

// The allocation is outside the Go heap and contains only packed words.
type ownershipArg struct {
	_    notInHeap
	word uint64
}

const ownershipArgBytes = unsafe.Sizeof(ownershipArg{})
const ownershipWorkerBytes = unsafe.Sizeof(ownershipWorker{})

// A block contains the workers, optional per-worker scratch, then a
// shared poll vector and its index. Allocation, lookup and retirement
// use the same read-only feature word. An ordinary runtime test binary
// exercises the full layout unless it explicitly selects another one.
var ownershipWorkerFeatures = ownershipabi.WorkerAll

const (
	ownershipSelectionBytes = unsafe.Sizeof(ownershipSelection{})
	ownershipMaskBytes      = unsafe.Sizeof(ownershipMasks{})
	ownershipPollBytes      = unsafe.Sizeof(ownershipPollFD{})
	ownershipLinkBytes      = unsafe.Sizeof(ownershipPollLinks{})
	ownershipPollSlotBytes  = ownershipPollBytes + ownershipLinkBytes
	_                       = uint64(1<<48 - ownershipabi.MaxWorkerID*(ownershipWorkerBytes+ownershipSelectionBytes+4*ownershipPollSlotBytes))
	_                       = ownershipSelectionBytes - ownershipMaskBytes
)

// A worker can wait on channels or descriptors, never both at once.
// A channel selection has room for a snapshot of all three fd sets.
//
//go:nosplit
func ownershipScratchBytes() uintptr {
	if ownershipWorkerFeatures&ownershipabi.WorkerSelect != 0 {
		return ownershipSelectionBytes
	}
	if ownershipWorkerFeatures&ownershipabi.WorkerMasks != 0 {
		return ownershipMaskBytes
	}
	return 0
}

// Return the required number of overflow entries, or zero when the
// inline vector suffices. Each epoll waiter can add one descriptor.
// All descriptor masks together can add at most FD_SETSIZE entries.
// Even a large masks-only group can use the inline vector.
//
//go:nosplit
func ownershipPollCapacity(waiters uintptr) uintptr {
	if ownershipWorkerFeatures&ownershipabi.WorkerEpoll == 0 {
		return 0
	}
	if ownershipWorkerFeatures&ownershipabi.WorkerMasks != 0 {
		waiters += ownershipFDSetSize
	}
	if waiters <= ownershipInlinePoll {
		return 0
	}
	return waiters
}

//go:nosplit
func ownershipBlockBytes(width uintptr) uintptr {
	// The block starting at slot width covers up to 2*width workers and main.
	return width*(ownershipWorkerBytes+ownershipScratchBytes()) + ownershipPollCapacity(2*width+1)*ownershipPollSlotBytes
}

// The first group is static. A subsequent block starting at slot 2^k
// contains 2^k slots. The high bit of a slot selects its block. The P owner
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
	ownershipWorkerBlocks[k] = (*ownershipWorker)(ownershipAlloc(ownershipBlockBytes(uintptr(slot))))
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
	if ownershipWorkerFeatures&ownershipabi.WorkerSelect == 0 {
		ownershipFatal()
	}
	return (*ownershipSelection)(ownershipScratchAt(slot))
}

// Return untyped storage only to the two accessors that check the
// selected layout. A masks-only record cannot hold a selection.
//
//go:nosplit
//go:noinline
func ownershipScratchAt(slot uint64) unsafe.Pointer {
	if slot < ownershipabi.InlineWorkers {
		return unsafe.Pointer(&ownershipWorkerSelections[slot&ownershipWorkerMask])
	}
	k := uint(sys.Len64(slot)-1) & 31
	block := ownershipWorkerBlocks[k]
	if slot >= ownershipabi.MaxWorkerID || block == nil {
		ownershipFatal()
	}
	width := uintptr(1) << k
	index := uintptr(slot) - width
	offset := width*ownershipWorkerBytes + index*ownershipScratchBytes()
	return add(unsafe.Pointer(block), offset)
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
			ownershipFree(unsafe.Pointer(block), ownershipBlockBytes(1<<k))
		}
	}
}

// Only the generated entry adapter reads a child snapshot. The slot stays
// attached to this G across suspension, stack growth and migration.
//
//go:nosplit
//go:noinline
func ownershipChildArg(i, count int) uint64 {
	gp := getg()
	w := ownershipWorkerAt(gp.goid - 1)
	if gp != &w.g || uint(i) >= uint(w.argc) || count != w.argc {
		ownershipFatal()
	}
	if i < len(w.args) {
		return w.args[i&1]
	}
	if w.extra == nil {
		ownershipFatal()
	}
	return (*ownershipArg)(add(unsafe.Pointer(w.extra), uintptr(i-len(w.args))*ownershipArgBytes)).word
}

// Reclaim the private tail at worker retirement or before releasing a
// directory containing cancelled or never dispatched children.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipDropArgs(w *ownershipWorker) {
	if w.argc > len(w.args) {
		if w.extra == nil {
			ownershipFatal()
		}
		ownershipFree(unsafe.Pointer(w.extra), uintptr(w.argc-len(w.args))*ownershipArgBytes)
		w.extra = nil
	} else if w.extra != nil {
		ownershipFatal()
	}
	w.argc = 0
}

// ownershipChildLoop starts another traversal of a lexical interval.
// The compiler verifies the interval and puts this operation on every
// entry to the loop body. Earlier sites outside it stay consumed. Neither
// live children nor their snapshots depend on this private cursor.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipChildLoop(first, last int) {
	gp := getg()
	w := ownershipWorkerAt(gp.goid - 1)
	if gp != &w.g || first < 1 || last < first || last >= ownershipabi.MaxWorkerID || int(w.lastChild) > last {
		ownershipFatal()
	}
	w.lastChild = uint32(first - 1)
	w.recurring = true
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
func ownershipSpawnChild(tag, ordinal, count int, first, second uint64, terminal bool, tail []uint64) bool {
	if count < 0 || len(tail) != max(0, count-2) || cap(tail) != len(tail) ||
		uintptr(len(tail)) > 1<<48/ownershipArgBytes || count < 2 && second != 0 || count == 0 && first != 0 {
		ownershipFatal()
	}
	// The parent can park during the batch join. Finish the copy before
	// that point so the child never holds a pointer into a movable stack.
	var extra unsafe.Pointer
	if len(tail) != 0 {
		size := uintptr(len(tail)) * ownershipArgBytes
		extra = ownershipAlloc(size)
		memmove(extra, unsafe.Pointer(unsafe.SliceData(tail)), size)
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
	// same target gets a distinct live slot with the same dispatch entry.
	// Within each traversal, skipped branches and short loops may
	// leave gaps in the increasing sequence of launch ordinals.
	record := w.entry % ownershipabi.ChildOffset
	if gp != &w.g || w.entry < 1 || w.entry > ownershipabi.MaxWorkerEntry ||
		record < 1 || record > ownershipabi.MaxWorkerID || tag < 1 || tag >= ownershipabi.MaxWorkerID ||
		ordinal <= int(w.lastChild) || ordinal >= ownershipabi.MaxWorkerID {
		ownershipFatal()
	}
	w.lastChild = uint32(ordinal)
	ownershipSpawn(false, tag*ownershipabi.ChildOffset+record, 1)
	// The scheduler cannot dispatch this slot until we yield or return.
	// No pointer to a parent frame crosses this publication.
	child := ownershipWorkerAt(uint64(ownershipHandoff.last) - 1)
	ownershipRegisterChild(w, child)
	if count != 0 {
		child.args[0], child.args[1] = first, second
		child.extra = (*ownershipArg)(extra)
		child.argc = count
	}
	if terminal {
		return false
	}
	return ownershipCompute()
}

// Reclaim a slot only after the scheduler has detached its stack, waits,
// snapshots and helpers. Timer cells belong to the heap by index, so
// resetting the entire record could discard another worker's deadline.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipRecycleWorker(w *ownershipWorker) {
	h := &ownershipHandoff
	if w.goid == 0 || w.goid > h.slots || w.nextSlot != 0 || w.treeRoot != 0 || w.descendants != 0 ||
		w.file != nil || w.selection != nil || w.interest != (ownershipInterest{}) ||
		w.stack.lo != 0 || w.schedlink != 0 || w.box.state != ownershipIdle || w.box.payload != nil {
		ownershipFatal()
	}
	w.nextSlot, h.free = h.free, uint32(w.goid)
	w.goid = 0
}
