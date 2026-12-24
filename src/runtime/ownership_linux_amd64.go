// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

//go:generate go run mkownershipcpu.go

import (
	"internal/abi"
	"internal/abi/ownershipabi"
	"internal/goarch"
	"internal/runtime/atomic"
	"internal/runtime/gc"
	"internal/runtime/sys"
	"unsafe"
)

// The goroutine descriptor owns the larger entry's stack and has a stable
// address across both gogo transitions.
var ownershipMainG g

// Called from the large-stack entry on g0.
func ownershipRunMain()

// gogo consumes SP, BP and ctxt. Retirement clears the remaining words.
// Revisit the context-switch protocol if the native gobuf layout changes.
var _ [6 * goarch.PtrSize]byte = [unsafe.Sizeof(gobuf{})]byte{}

// The detached G is exclusively owned. The switch assembly and these
// Go checks access its native status as one word even with inlining disabled.
var _ [4]byte = [unsafe.Sizeof(atomic.Uint32{})]byte{}

var _ [ownershipabi.RecursiveGuardOffset]byte = [unsafe.Offsetof(g{}.stackguard1)]byte{}

// The linker publishes the initial main and worker heights and the
// maximum stack needed for one guarded recursive activation.
type ownershipStackBudget struct {
	initial uintptr
	step    uintptr
	limit   uintptr // maximum usable reservation, zero on fixed stacks
}

// The permanent guard covers the larger of the startup chain and
// one recursive step. Round up to whole pages, retaining the same
// minimum guard for small stacks regardless of the maximum frame size.
// Both allocation and release use the immutable linker budget.
//
//go:nosplit
func ownershipStackGuard(b ownershipStackBudget) uintptr {
	const page = ownershipabi.StackPageSize
	size := max(b.initial, b.step, ownershipabi.MinStackGrowth)
	return (size + page - 1) &^ (page - 1)
}

// The linker seals this table after checking the final call graph.
// For fixed stacks workerClear includes the return slot and all reachable
// worker frames, rounded up to a cache line. Zero forbids caching.
var ownershipStackSizes = struct {
	main, worker ownershipStackBudget
	workerClear  uintptr
}{
	main:        ownershipStackBudget{initial: ownershipabi.StackSize},
	worker:      ownershipStackBudget{initial: ownershipabi.StackSize},
	workerClear: ownershipabi.StackSize,
}

var _ [goarch.DefaultPhysPageSize]byte = [ownershipabi.StackPageSize]byte{}

// Only the scheduling M accesses this storage. A whole batch can park
// on one M, so size the cache by the inline worker count. Keep at most
// one batch of cleared minimum-size stacks until the joined loop ends.
// The protected half of each mapping stays inaccessible throughout.
var ownershipIdleStacks struct {
	run    ownershipStackRun
	active bool
	n      uint
	stack  [ownershipabi.InlineWorkers]*notInHeap // first usable byte
}

// A growing stack keeps a fixed high address throughout its lifetime.
// The scheduler sets its reservation before starting the G and clears
// it after detachment. Only the running G reads it in between.
var ownershipStackLimits struct {
	main uintptr
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipStackLimit(gp *g) *uintptr {
	if gp == &ownershipMainG {
		return &ownershipStackLimits.main
	}
	if gp.goid == 0 {
		ownershipFatal()
	}
	return &ownershipWorkerAt(gp.goid - 1).limit
}

// ownershipReserveStack reserves inaccessible address space. On ENOMEM
// the caller can retry a smaller reservation before publishing the G.
func ownershipReserveStack(size uintptr) unsafe.Pointer

// ownershipStackAlloc gives a detached G a guarded mapping and returns
// the usable base for initializing its launch frame. The caller on g0
// has exclusive access to the descriptor.
//
//go:nosplit
//go:nowritebarrierrec
func ownershipStackAlloc(gp *g) unsafe.Pointer {
	status := *(*uint32)(unsafe.Pointer(&gp.atomicstatus))
	if getg() != getg().m.g0 || gp.m != nil || status != _Gidle || gp.stack.lo != 0 || gp.stack.hi != 0 ||
		gp.sched.sp != 0 || gp.sched.pc != 0 || gp.sched.g != 0 || gp.sched.ctxt != nil ||
		gp.sched.lr != 0 || gp.sched.bp != 0 {
		ownershipFatal()
	}
	budget := ownershipStackSizes.worker
	if gp == &ownershipMainG {
		budget = ownershipStackSizes.main
	}
	size := budget.initial
	if size < ownershipabi.StackSize || size > ownershipabi.MaxStackSize || budget.step > ownershipabi.MaxStackSize || size%ownershipabi.StackPageSize != 0 {
		ownershipFatal()
	}
	var usable unsafe.Pointer
	idle := &ownershipIdleStacks
	if gp != &ownershipMainG && idle.run.queued != 0 {
		// Count this launch when checking whether a full reservation
		// can be consumed, including exactly InlineWorkers launches.
		if !idle.active && budget.step == 0 {
			usable = ownershipTakeFixedStack(&idle.run, 2*size)
		}
		idle.run.queued--
	}
	if budget.step != 0 {
		slot := ownershipStackLimit(gp)
		if *slot != 0 {
			ownershipFatal()
		}
		// Reserve without charging writable pages for the entire stack.
		// Open only the linker-sized suffix. Keep a permanent guard even
		// when an address-space limit forces a smaller reservation.
		guard := ownershipStackGuard(budget)
		limit := budget.limit
		if limit < guard || limit > ownershipabi.MaxStackGrowth || limit&(limit-1) != 0 {
			ownershipFatal()
		}
		for {
			base := ownershipReserveStack(guard + limit)
			if base != nil {
				usable = unsafe.Add(base, guard+limit-size)
				if !ownershipOpenStack(uintptr(usable), size) {
					ownershipUnmap(uintptr(base), guard+limit)
					ownershipFatal()
				}
				*slot = limit
				break
			}
			if limit/2 < guard {
				ownershipFatal()
			}
			limit /= 2
		}
	} else if gp != &ownershipMainG && size == ownershipabi.StackSize && idle.n != 0 {
		idle.n--
		i := idle.n % uint(len(idle.stack))
		usable = unsafe.Pointer(idle.stack[i])
		idle.stack[i] = nil
	} else if usable == nil {
		base := ownershipMap(2 * size)
		if !ownershipProtectStack(base, size) {
			ownershipUnmap(uintptr(base), 2*size)
			ownershipFatal()
		}
		usable = unsafe.Add(base, size)
	}
	lo := uintptr(usable)
	gp.stack = stack{lo: lo, hi: lo + size}
	gp.stackguard0 = lo + stackGuard
	// A fixed stack must never bypass an unexpected growth check.
	gp.stackguard1 = ^uintptr(0)
	if budget.step != 0 {
		gp.stackguard1 = lo + budget.step
	}
	return usable
}

// All fixed workers share a single linker-proved depth bound. The
// lower part of each usable stack has never been touched since mmap.
//
//go:nosplit
//go:noinline
func ownershipClearFixedStack(hi uintptr) unsafe.Pointer {
	size := ownershipStackSizes.worker.initial
	n := ownershipStackSizes.workerClear
	if n == 0 || n > size || n%ownershipabi.StackClearAlign != 0 {
		ownershipFatal()
	}
	memclrNoHeapPointers(unsafe.Pointer(hi-n), n)
	return unsafe.Pointer(hi - size)
}

// ownershipStackFree runs on g0 after the caller has withdrawn gp from
// runnable and wait queues and released any owners held by its frames.
// No other goroutine may still use the stack or resume the descriptor.
//
//go:nosplit
//go:nowritebarrierrec
func ownershipStackFree(gp *g) {
	budget := ownershipStackSizes.worker
	if gp == &ownershipMainG {
		budget = ownershipStackSizes.main
	}
	size := budget.initial
	stk := gp.stack
	total := 2 * size
	var slot *uintptr
	if budget.step != 0 {
		slot = ownershipStackLimit(gp)
		limit := *slot
		size = stk.hi - stk.lo
		guard := ownershipStackGuard(budget)
		total = guard + limit
		if limit < guard || limit > budget.limit || limit&(limit-1) != 0 ||
			size < budget.initial || size > limit || size%ownershipabi.StackPageSize != 0 || stk.hi < total {
			ownershipFatal()
		}
	}
	status := (*uint32)(unsafe.Pointer(&gp.atomicstatus))
	if getg() != getg().m.g0 || gp.m != nil || getg().m.curg == gp ||
		(*status != _Gidle && *status != _Gdead) || gp.waiting != nil || gp.schedlink != 0 ||
		gp.sched.sp != 0 || gp.sched.bp != 0 || gp.sched.ctxt != nil ||
		gp._defer != nil || gp._panic != nil || gp.param != nil || gp.syscallsp != 0 || gp.syscallbp != 0 ||
		stk.lo < size || stk.hi-stk.lo != size {
		ownershipFatal()
	}
	gp.sched.pc = 0
	gp.sched.g = 0
	gp.sched.lr = 0
	gp.stktopsp = 0
	gp.stackguard0 = 0
	gp.stackguard1 = 0
	gp.stack = stack{}
	*status = _Gidle
	idle := &ownershipIdleStacks
	if gp != &ownershipMainG && slot == nil && size == ownershipabi.StackSize && idle.active && idle.n < uint(len(idle.stack)) {
		idle.stack[idle.n%uint(len(idle.stack))] = (*notInHeap)(ownershipClearFixedStack(stk.hi))
		idle.n++
		return
	}
	if gp != &ownershipMainG && slot == nil && total <= ownershipStackRunBytes && (idle.run.wide || idle.run.stream) && !idle.active {
		ownershipRetireFixedStack(&idle.run, stk.hi-total, total)
		return
	}
	ownershipUnmap(stk.hi-total, total)
	if slot != nil {
		*slot = 0
	}
}

// ownershipProtectStack protects the lower half of a fixed stack.
//
//go:noescape
func ownershipProtectStack(base unsafe.Pointer, size uintptr) bool

// Only the two entry points without a scheduler set ownershipSerial.
// The worker entry and ordinary runtime tests always use atomic updates.
// A successful claim remains live until release in either configuration.
var ownershipSerial bool

// Each bitmap occupies one aligned machine word. This holds both for
// the static pools and for the first word of an overflow page.
type ownershipBitmap uint64

var _ [8]byte = [unsafe.Alignof(ownershipBitmap(0))]byte{}

//go:nosplit
func (b *ownershipBitmap) load() uint64 {
	return atomic.Load64((*uint64)(b))
}

// The caller loaded old and cannot yield between that load and this
// update. In a single-threaded process no other code can change the word.
//
//go:nosplit
func (b *ownershipBitmap) update(old, next uint64) bool {
	if ownershipSerial {
		*b = ownershipBitmap(next)
		return true
	}
	return atomic.Cas64((*uint64)(b), old, next)
}

// Each set bit denotes a slot with one owner. The owner may transfer the
// allocation to another worker before release. Slot contents never hold Go
// pointers, and the pool backing arrays have fixed addresses.
type ownershipCell [8]uint64

// Keep small allocations in a bounded 64 KiB pool. Search one word
// at a time, starting with the first so small live sets touch few pages.
// No separate index or lock is needed when another worker frees a slot.
var ownershipCells [16][64]ownershipCell
var ownershipUsed [len(ownershipCells)]ownershipBitmap

// Bound medium storage to 512 KiB of zero-initialized static memory.
// The kernel backs pages on demand. Overflow uses mmap.
type ownershipPage [pageSize / 8]uint64

var ownershipPages [64]ownershipPage
var ownershipPagesUsed ownershipBitmap

// A sized make can claim up to a quarter of the page pool. It owns
// exactly the requested bytes, even if the last page is only partly used.
// Growth has a separate reserve so a small append need not claim and
// clear the largest possible span.
const (
	ownershipMaxSpan  = unsafe.Sizeof(ownershipPages) / 4
	ownershipGrowSpan = 8 * unsafe.Sizeof(ownershipPage{})
)

// Zero denotes a single page or a free slot. A run records its byte
// count at the first slot and 1 in every interior slot. Only the owner
// changes these markers, between claiming and releasing the entire run.
var ownershipSpanUsed [len(ownershipPages)]uint32

//go:nosplit
func ownershipClaimSpan(size uintptr) unsafe.Pointer {
	if size <= pageSize || size > ownershipMaxSpan {
		return nil
	}
	pages := (size + pageSize - 1) / pageSize
	mask := uint64(1)<<pages - 1
	for {
		old := ownershipPagesUsed.load()
		// A possible start needs a free bit at every offset. The
		// shifts also exclude starts too close to the end of the pool.
		starts := ^old
		for i := uintptr(1); i < pages; i++ {
			starts &= ^old >> i
		}
		if starts == 0 {
			return nil
		}
		slot := uintptr(sys.TrailingZeros64(starts))
		if slot >= uintptr(len(ownershipPages)) {
			ownershipFatal()
			return nil
		}
		if !ownershipPagesUsed.update(old, old|mask<<slot) {
			continue
		}
		atomic.Store(&ownershipSpanUsed[slot], uint32(size))
		p := unsafe.Pointer(&ownershipPages[slot])
		if raceenabled {
			racemalloc(p, pages*pageSize)
			racewriterangepc(p, pages*pageSize, sys.GetCallerPC(), abi.FuncPCABIInternal(ownershipClaimSpan))
		}
		ownershipPages[slot] = ownershipPage{}
		for i := slot + 1; i < slot+pages; i++ {
			if i >= uintptr(len(ownershipPages)) {
				ownershipFatal()
				return nil
			}
			atomic.Store(&ownershipSpanUsed[i], 1)
			ownershipPages[i] = ownershipPage{}
		}
		return p
	}
}

// ownershipClaim returns a slot in mask, or 64 if all such slots are in use.
// Only the successful claimant can access the payload until release.
//
//go:nosplit
func ownershipClaim(used *ownershipBitmap, mask uint64) uint {
	for {
		old := used.load()
		free := mask &^ old
		if free == 0 {
			return 64
		}
		bit := free & -free
		if used.update(old, old|bit) {
			return uint(sys.TrailingZeros64(bit))
		}
	}
}

// ownershipAlloc returns size zeroed bytes. A larger pool slot may have
// an uncleared suffix. Callers must request all bytes they can expose,
// including spare slice capacity and the map's entry and bucket arrays.
//
//go:nosplit
func ownershipAlloc(size uintptr) unsafe.Pointer {
	switch {
	case size == 0:
		ownershipFatal()
	case size <= unsafe.Sizeof(ownershipCell{}):
		const mask = 1<<len(ownershipCells[0]) - 1
		for bank := range ownershipUsed {
			slot := ownershipClaim(&ownershipUsed[bank], mask)
			if slot >= uint(len(ownershipCells[0])) {
				continue
			}
			cell := &ownershipCells[bank][slot]
			if raceenabled {
				racemalloc(unsafe.Pointer(cell), unsafe.Sizeof(*cell))
				racewriterangepc(unsafe.Pointer(cell), unsafe.Sizeof(*cell), sys.GetCallerPC(), abi.FuncPCABIInternal(ownershipAlloc))
			}
			*cell = ownershipCell{}
			return unsafe.Pointer(cell)
		}
		return ownershipClaimCell()
	case size <= unsafe.Sizeof(ownershipPage{}):
		const mask = 1<<len(ownershipPages) - 1
		if slot := ownershipClaim(&ownershipPagesUsed, mask); slot < uint(len(ownershipPages)) {
			page := &ownershipPages[slot]
			if raceenabled {
				racemalloc(unsafe.Pointer(page), unsafe.Sizeof(*page))
				racewriterangepc(unsafe.Pointer(page), unsafe.Sizeof(*page), sys.GetCallerPC(), abi.FuncPCABIInternal(ownershipAlloc))
			}
			// Only the requested prefix can be exposed. Clearing a fixed
			// prefix keeps these stores inline even in unoptimized builds.
			switch {
			case size <= 256:
				*(*[32]uint64)(page[:]) = [32]uint64{}
			case size <= 4096:
				*(*[512]uint64)(page[:]) = [512]uint64{}
			default:
				*page = ownershipPage{}
			}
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
	cellOffset := uintptr(ptr) - uintptr(unsafe.Pointer(&ownershipCells[0]))
	bank := cellOffset / unsafe.Sizeof(ownershipCells[0])
	pageOffset := uintptr(ptr) - uintptr(unsafe.Pointer(&ownershipPages[0]))
	var used *ownershipBitmap
	var slot, slotSize uintptr
	mask := uint64(1)
	switch {
	case bank < uintptr(len(ownershipUsed)):
		if cellOffset%cellSize != 0 || size > cellSize {
			ownershipFatal()
		}
		used, slot, slotSize = &ownershipUsed[bank], cellOffset/cellSize%uintptr(len(ownershipCells[0])), cellSize
	case pageOffset < unsafe.Sizeof(ownershipPages):
		if pageOffset%pageSize != 0 || size <= cellSize {
			ownershipFatal()
		}
		used, slot, slotSize = &ownershipPagesUsed, pageOffset/pageSize, pageSize
		if span := uintptr(atomic.Load(&ownershipSpanUsed[slot])); span != 0 {
			if span != size || size <= pageSize || size > ownershipMaxSpan {
				ownershipFatal()
			}
			pages := (size + pageSize - 1) / pageSize
			mask = 1<<pages - 1
			slotSize = pages * pageSize
			for i := slot; i < slot+pages; i++ {
				if i >= uintptr(len(ownershipSpanUsed)) {
					ownershipFatal()
					return
				}
				atomic.Store(&ownershipSpanUsed[i], 0)
			}
		} else if size > pageSize {
			ownershipFatal()
		}
	case size <= cellSize:
		offset := uintptr(ptr) % ownershipCellPage
		if offset == 0 || offset%cellSize != 0 {
			ownershipFatal()
		}
		ownershipRetireCell(unsafe.Add(ptr, -int(offset)), 1<<(offset/cellSize))
		return
	default:
		ownershipUnmap(uintptr(ptr), size)
		return
	}

	// End the detector lifetime before releasing the slot. Its next owner
	// can access the payload immediately after the bitmap update.
	if raceenabled {
		racefree(ptr, slotSize)
	}
	bit := mask << slot
	for {
		old := used.load()
		if old&bit != bit {
			ownershipFatal()
		}
		if used.update(old, old&^bit) {
			return
		}
	}
}

func ownershipMap(size uintptr) unsafe.Pointer

// ownershipUnmap takes the kernel address and size of an off-heap mapping.
func ownershipUnmap(addr, size uintptr)

func ownershipFatal()

// ownershipSliceStorage records the allocation to release when a checked
// slice grows again or leaves scope. Stack backing arrays have no entry.
// The compiler constructs the matching two-word record in the owner's frame.
type ownershipSliceStorage struct {
	base  *notInHeap
	bytes uintptr
}

// ownershipAppendSlice implements append(dst, src...) for pointer-free
// scalar elements. The source can be a slice of dst, including a view
// of elements beyond dst.len. Growth only preserves the first dst.len
// elements and can move the mapping, so an aliased allocation must
// remain live until after the copy.
//
//go:nosplit
func ownershipAppendSlice(dst slice, src unsafe.Pointer, n int, width uintptr, storage *ownershipSliceStorage) slice {
	if n == 0 {
		return dst
	}
	oldLen := dst.len
	newLen := oldLen + n
	var retired ownershipSliceStorage
	if uint(newLen) > uint(dst.cap) {
		if storage.base != nil && uintptr(src)-uintptr(unsafe.Pointer(storage.base)) < storage.bytes {
			retired = *storage
			*storage = ownershipSliceStorage{}
		}
		dst = ownershipGrowSlice(dst.array, newLen, dst.cap, n, width, storage, false, 0)
	} else {
		dst.len = newLen
	}
	memmove(add(dst.array, uintptr(oldLen)*width), src, uintptr(n)*width)
	if retired.base != nil {
		ownershipFree(unsafe.Pointer(retired.base), retired.bytes)
	}
	return dst
}

//go:nosplit
func ownershipSliceBytes(size uintptr) uintptr {
	return ownershipRoundSlice(size, false)
}

// Match roundupsize, including the capacity Go exposes for arrays
// of pointers. The header affects rounding only. Ownership allocations
// do not store GC metadata.
//
//go:nosplit
func ownershipRoundSlice(size uintptr, pointers bool) uintptr {
	if size > maxSmallSize-gc.MallocHeaderSize {
		return (size + pageSize - 1) &^ (pageSize - 1)
	}
	var header uintptr
	if pointers && size > gc.MinSizeForMallocHeader {
		header = gc.MallocHeaderSize
	}
	for _, class := range &gc.SizeClassToSize {
		if uintptr(class) >= size+header {
			return uintptr(class) - header
		}
	}
	ownershipFatal()
	return 0
}

// ownershipSliceSize checks both factors before multiplication. On
// amd64 maxAlloc is at most 1<<48, leaving room for every allowed width.
//
//go:nosplit
func ownershipSliceSize(count int, width uintptr) uintptr {
	if width == 0 || width > 128 || uintptr(count) > maxAlloc || uintptr(count)*width > maxAlloc {
		ownershipFatal()
	}
	return uintptr(count) * width
}

// ownershipMakeSlice preserves both bounds supplied by make. The
// caller records the complete allocation even for an empty prefix.
//
//go:nosplit
func ownershipMakeSlice(length, capacity int, width uintptr) slice {
	if uint(length) > uint(capacity) {
		ownershipFatal()
		return slice{}
	}
	if capacity == 0 {
		return slice{array: unsafe.Pointer(&zerobase)}
	}
	size := ownershipSliceSize(capacity, width)
	var p unsafe.Pointer
	if size > pageSize {
		p = ownershipClaimSpan(size)
	}
	if p == nil {
		p = ownershipAlloc(size)
	}
	return slice{p, length, capacity}
}

// A transferred header may start inside an allocation or hide its tail.
// Prove the entire accessible interval belongs to this record without
// forming a pointer past the end. Empty, non-nil slices can have zero
// capacity and still keep a backing allocation alive.
//
//go:nosplit
//go:noinline
func ownershipCheckSlice(s slice, storage *ownershipSliceStorage, width uintptr) uintptr {
	size := ownershipSliceSize(s.cap, width)
	if uint(s.len) > uint(s.cap) {
		ownershipFatal()
	}
	if storage.base == nil {
		if storage.bytes != 0 || size != 0 || s.array != nil && s.array != unsafe.Pointer(&zerobase) {
			ownershipFatal()
		}
		return 0
	}
	offset := uintptr(s.array) - uintptr(unsafe.Pointer(storage.base))
	if storage.bytes == 0 || offset > storage.bytes || size > storage.bytes-offset || width == 0 || offset%width != 0 {
		ownershipFatal()
	}
	return size
}

// Move the allocation record with its header. Both slots remain in
// lexical cleanup order. No user code can observe a partial exchange.
//
//go:nosplit
func ownershipMoveSlice(s slice, from, to *ownershipSliceStorage, width uintptr) slice {
	ownershipCheckSlice(s, from, width)
	if from == to || from.base != nil && from.base == to.base {
		ownershipFatal()
	}
	old := *to
	*to = *from
	*from = ownershipSliceStorage{}
	if old.base != nil {
		ownershipFree(unsafe.Pointer(old.base), old.bytes)
	}
	return s
}

// ownershipTransferStorage tries to give an unshifted allocation to
// a value whose header implies its release size. The caller relinquishes
// storage only on success. A failed resize leaves the original owner
// intact so that the caller can still copy from it.
//
// A reservation larger than the largest pool span is necessarily a
// private mapping. Keep small results in the ordinary allocation pools.
//
//go:nosplit
//go:noinline
func ownershipTransferStorage(base unsafe.Pointer, size uintptr, storage *ownershipSliceStorage) unsafe.Pointer {
	if base == nil || base != unsafe.Pointer(storage.base) || size == 0 {
		return nil
	}
	if size == storage.bytes {
		return base
	}
	if size > storage.bytes || size <= pageSize || storage.bytes <= ownershipMaxSpan {
		return nil
	}
	return ownershipResize(base, storage.bytes, size)
}

// Return a pointer-free array through the ordinary slice ABI. The
// caller reconstructs the release size from cap and element width.
// Growth can reserve extra pages or leave part of a trailing element.
// In that case preserve every accessible element, including the tail
// of a truncated slice, before releasing the private reservation.
//
//go:nosplit
func ownershipReturnSlice(s slice, storage *ownershipSliceStorage, width uintptr) slice {
	size := ownershipCheckSlice(s, storage, width)
	if storage.base == nil {
		return s
	}
	if p := ownershipTransferStorage(s.array, size, storage); p != nil {
		return slice{p, s.len, s.cap}
	}
	out := ownershipMakeSlice(s.len, s.cap, width)
	if size != 0 {
		memmove(out.array, s.array, size)
	}
	ownershipFree(unsafe.Pointer(storage.base), storage.bytes)
	return out
}

// ownershipCloneSlice creates the backing array for append([]T{}, s...).
// A clone crosses the call boundary as a normal slice. Allocate exactly
// cap*width bytes, without the private reserve used for local growth.
//
//go:nosplit
func ownershipCloneSlice(s slice, width uintptr, nilBase bool) slice {
	if s.len == 0 {
		if nilBase {
			return slice{}
		}
		return slice{array: unsafe.Pointer(&zerobase)}
	}
	n := ownershipSliceSize(s.len, width)
	count := ownershipSliceCount(ownershipSliceBytes(n), width)
	p := ownershipAlloc(uintptr(count) * width)
	memmove(p, s.array, n)
	return slice{p, s.len, count}
}

// ownershipSliceCount returns the number of whole elements in size.
// A variable division would introduce a panicdivide call into the
// freestanding runtime, even in a build with optimizations disabled.
// Use one shift for common sizes. For other widths, divide by shifted
// subtraction once per growth. size <= maxAlloc and width <= 128, so
// even the largest shifted divisor fits in a uintptr on this target.
//
//go:nosplit
func ownershipSliceCount(size, width uintptr) int {
	if width&(width-1) == 0 {
		return int(size >> (uint(sys.TrailingZeros64(uint64(width))) & 63))
	}
	var count int
	for k := sys.Len64(uint64(size)); k > 0; k-- {
		shift := uint(k - 1)
		if d := width << shift; d <= size {
			size -= d
			count |= 1 << shift
		}
	}
	return count
}

//go:nosplit
func ownershipGrowSlice(old unsafe.Pointer, newLen, oldCap, num int, width uintptr, storage *ownershipSliceStorage, pointers bool, bufferLimit int) slice {
	if pointers && width != goarch.PtrSize && width != 2*goarch.PtrSize && width != unsafe.Sizeof(slice{}) || num <= 0 || newLen < num || newLen-num > oldCap || newLen <= oldCap {
		ownershipFatal()
	}
	capacity := nextslicecap(newLen, oldCap)
	if newLen <= bufferLimit {
		// Match growsliceBuf even when the old array cannot
		// grow in place in the frame buffer.
		capacity = newLen
	}
	size := ownershipRoundSlice(ownershipSliceSize(capacity, width), pointers)
	// Allocation classes are measured in bytes. A partial trailing
	// element is not part of the capacity, but is part of the release.
	count := ownershipSliceCount(size, width)
	const pageBytes = unsafe.Sizeof(ownershipPage{})
	base := unsafe.Pointer(storage.base)
	pooled := uintptr(base)-uintptr(unsafe.Pointer(&ownershipPages)) < unsafe.Sizeof(ownershipPages)
	if storage.base != nil {
		ownershipCheckSlice(slice{old, newLen - num, oldCap}, storage, width)
	}
	if size > maxAlloc {
		ownershipFatal()
	}

	// Only an unshifted header can grow in place. A full slice
	// expression may have hidden initialized elements past oldCap.
	// Clear any newly exposed portion, including spare capacity.
	oldSize := uintptr(oldCap) * width
	if pooled && old == base && storage.bytes == ownershipGrowSpan && size <= ownershipGrowSpan {
		memclrNoHeapPointers(add(old, oldSize), size-oldSize)
		return slice{old, newLen, count}
	}
	// Resizing is valid only for a private mapping. On failure the
	// old mapping is still valid.
	if !pooled && old == base && storage.bytes > pageBytes && storage.bytes-oldSize < width {
		if p := ownershipResize(old, storage.bytes, size); p != nil {
			storage.base = (*notInHeap)(p)
			storage.bytes = size
			return slice{p, newLen, count}
		}
	}

	// A fresh append can claim at most one growth reserve. An
	// existing pooled slice can grow to the same limit as a sized
	// make. Above the reserve, claim only the rounded size.
	reserve := size
	var p unsafe.Pointer
	if size > pageBytes && (pooled || storage.bytes <= pageBytes && size <= ownershipGrowSpan) {
		span := max(size, ownershipGrowSpan)
		if p = ownershipClaimSpan(span); p != nil {
			reserve = span
		}
	}
	if p == nil {
		p = ownershipAlloc(size)
	}
	if oldLen := newLen - num; oldLen != 0 {
		memmove(p, old, uintptr(oldLen)*width)
	}
	if storage.base != nil {
		ownershipFree(unsafe.Pointer(storage.base), storage.bytes)
	}
	storage.base = (*notInHeap)(p)
	storage.bytes = reserve
	return slice{p, newLen, count}
}

// These are bit copies. A numeric conversion would lose signed zero
// and the NaN payload. Narrow before taking the address of a uint32
// so the word format is independent of byte order.
//
//go:nosplit
func ownershipFloat32Bits(x float32) uint64 { return uint64(*(*uint32)(unsafe.Pointer(&x))) }

//go:nosplit
func ownershipFloat64Bits(x float64) uint64 { return *(*uint64)(unsafe.Pointer(&x)) }

//go:nosplit
func ownershipFloat32Value(bits uint64) float32 {
	x := uint32(bits)
	return *(*float32)(unsafe.Pointer(&x))
}

//go:nosplit
func ownershipFloat64Value(bits uint64) float64 { return *(*float64)(unsafe.Pointer(&bits)) }

// Exchange two initialized slots without transferring ownership out
// of the array. Index expressions and exclusive access are checked by
// the compiler. The operation neither allocates nor suspends.
//
//go:nosplit
func ownershipSwapPointers(s slice, i, j int) {
	if s.array == nil || s.len <= 0 || s.len > s.cap || uint(i) >= uint(s.len) || uint(j) >= uint(s.len) {
		ownershipFatal()
	}
	a := (**notInHeap)(add(s.array, uintptr(i)*goarch.PtrSize))
	b := (**notInHeap)(add(s.array, uintptr(j)*goarch.PtrSize))
	if *a == nil || *b == nil || i != j && *a == *b {
		ownershipFatal()
	}
	*a, *b = *b, *a
}

// The index and sole ownership of the incoming element are checked
// by the compiler. Install it before releasing the displaced object.
//
//go:nosplit
func ownershipReplacePointer(s slice, i int, value *notInHeap, size uintptr) {
	if uint(i) >= uint(s.len) || uint(s.len) > uint(s.cap) || value == nil || size == 0 {
		ownershipFatal()
	}
	slot := (**notInHeap)(add(s.array, uintptr(i)*goarch.PtrSize))
	old := *slot
	if old == nil || old == value {
		ownershipFatal()
	}
	*slot = value
	ownershipFree(unsafe.Pointer(old), size)
}

// Take the last initialized element from private ownership storage.
// The compiler shortens the header immediately after this call. Slots
// outside the new length must not retain a previous generation.
//
//go:nosplit
func ownershipTakePointer(s slice) *notInHeap {
	if s.array == nil || s.len <= 0 || s.len > s.cap {
		ownershipFatal()
	}
	slot := (**notInHeap)(add(s.array, uintptr(s.len-1)*goarch.PtrSize))
	value := *slot
	if value == nil {
		ownershipFatal()
	}
	*slot = nil
	return value
}

// The caller releases the backing array after its elements.
//
//go:nosplit
func ownershipDropPointers(s slice, size uintptr) {
	if uint(s.len) > uint(s.cap) || size == 0 {
		ownershipFatal()
	}
	for i := s.len; i > 0; i-- {
		slot := (**notInHeap)(add(s.array, uintptr(i-1)*goarch.PtrSize))
		p := *slot
		*slot = nil
		ownershipFree(unsafe.Pointer(p), size)
	}
}

// Each committed row is either empty without storage or owns exactly
// cap*width bytes, the same contract as a returned slice. Never follow
// stale copies in the unused tail of a grown backing array.
//
//go:nosplit
func ownershipDropRows(s slice, width uintptr) {
	if uint(s.len) > uint(s.cap) || width == 0 || width > 128 {
		ownershipFatal()
	}
	for i := s.len; i > 0; i-- {
		slot := (*notInHeapSlice)(add(s.array, uintptr(i-1)*unsafe.Sizeof(slice{})))
		row := *slot
		if uint(row.len) > uint(row.cap) {
			ownershipFatal()
		}
		*slot = notInHeapSlice{}
		if row.cap != 0 {
			ownershipFree(unsafe.Pointer(row.array), ownershipSliceSize(row.cap, width))
		}
	}
}

//go:noescape
func ownershipResize(ptr unsafe.Pointer, oldSize, newSize uintptr) unsafe.Pointer

// Generic dictionaries may retain the string equality descriptor.
// The checked runtime has no stack-growth entry for ordinary strequal.
//
//go:nosplit
func ownershipStringEqual(p, q unsafe.Pointer) bool {
	return *(*string)(p) == *(*string)(q)
}

// The linker supplies one immutable descriptor per checked initializer,
// in the same dependency and source order as runtime.main.
var ownershipInits []func()

//go:nosplit
func ownershipRunInits() {
	for _, initfn := range ownershipInits {
		initfn()
	}
}

// No checked goroutine can suspend between the two writes.
//
//go:nosplit
func ownershipWriteln(s string) {
	ownershipWrite(s)
	ownershipWrite("\n")
}

// The current activation, including this check, fits on entry. Ensure
// that its next recursive call can reach the same check. The interval
// grows downwards without moving frames or changing interior pointers.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipStackCheck() {
	gp := getg()
	sp := sys.GetCallerSP()
	need := ownershipStackSizes.worker.step
	if gp == &ownershipMainG {
		need = ownershipStackSizes.main.step
	}
	lo, hi := gp.stack.lo, gp.stack.hi
	if sp < lo || sp > hi || need == 0 {
		ownershipFatal()
		return
	}
	if sp-lo >= need {
		return
	}
	size := ownershipStackTarget(hi-lo, hi-sp, need, *ownershipStackLimit(gp))
	if size == 0 {
		ownershipFatal()
		return
	}
	next := hi - size
	if !ownershipOpenStack(next, lo-next) {
		ownershipFatal()
		return
	}
	gp.stack.lo = next
	gp.stackguard0 = next + stackGuard
	gp.stackguard1 = next + need
}

func ownershipOpenStack(base, size uintptr) bool

// ownershipStackTarget returns the smallest doubled reservation that
// fits the next activation, capped at the stack limit. A zero target
// means the request is invalid or would reach the permanent guard.
//
//go:nosplit
func ownershipStackTarget(size, used, need, limit uintptr) uintptr {
	if limit < ownershipabi.MinStackGrowth || limit > ownershipabi.MaxStackGrowth || limit&(limit-1) != 0 {
		return 0
	}
	if size < ownershipabi.StackSize || size > limit || size%ownershipabi.StackPageSize != 0 ||
		used > size || need == 0 || need > limit-used {
		return 0
	}
	for size < used+need {
		size = min(2*size, limit)
	}
	return size
}
