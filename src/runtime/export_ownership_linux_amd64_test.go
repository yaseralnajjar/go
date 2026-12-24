// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"unsafe"
)

var OwnershipAlloc = ownershipAlloc
var OwnershipFree = ownershipFree
var OwnershipClaimSpan = ownershipClaimSpan

func OwnershipMakeBytes(n uintptr) unsafe.Pointer {
	return ownershipMakeSlice(0, int(n), 1).array
}

func OwnershipGrowBytes(b []byte, size uintptr, n int) ([]byte, uintptr) {
	base := unsafe.SliceData(b)
	storage := ownershipSliceStorage{(*notInHeap)(unsafe.Pointer(base)), size}
	s := ownershipGrowSlice(unsafe.Pointer(base), n, cap(b), n-len(b), 1, &storage, false, 0)
	return unsafe.Slice((*byte)(s.array), s.cap)[:s.len], storage.bytes
}

var OwnershipSliceBytes = ownershipSliceBytes
var OwnershipSliceCount = ownershipSliceCount

func OwnershipRoundedBytes(n uintptr) uintptr { return roundupsize(n, true) }

var OwnershipConcat = ownershipConcat
var OwnershipBytesString = ownershipBytesString
var OwnershipFreeString = ownershipFreeString

const OwnershipSpanBytes = ownershipMaxSpan
const OwnershipPageBytes = unsafe.Sizeof(ownershipPage{})

// OwnershipPoolBits is called after all concurrent allocators and releasers
// have synchronized with the test goroutine.
func OwnershipPoolBits() (cells [len(ownershipUsed)]uint64, pages uint64) {
	for i := range ownershipUsed {
		cells[i] = ownershipUsed[i].load()
	}
	return cells, ownershipPagesUsed.load()
}

var OwnershipStackTarget = ownershipStackTarget

func OwnershipTestStackSize() uintptr {
	s := getg().stack
	return s.hi - s.lo
}

// OwnershipTestStack is a detached G. Tests never put it on a run queue.
type OwnershipTestStack struct{ gp g }

func (s *OwnershipTestStack) Alloc() []byte {
	var base unsafe.Pointer
	systemstack(func() { base = ownershipStackAlloc(&s.gp) })
	return unsafe.Slice((*byte)(base), s.gp.stack.hi-s.gp.stack.lo)
}

func (s *OwnershipTestStack) Free() {
	systemstack(func() { ownershipStackFree(&s.gp) })
}

func (s *OwnershipTestStack) Retired() bool {
	gp := &s.gp
	return gp.stack == (stack{}) && gp.stackguard0 == 0 && gp.stackguard1 == 0 &&
		gp.stktopsp == 0 && gp.sched == (gobuf{}) && gp.atomicstatus.Load() == _Gidle
}

// Model a completed G after gogo has consumed SP and BP. Its PC and
// identity still refer to the old launch and must be cleared at retirement.
func (s *OwnershipTestStack) SaveContext() {
	gp := &s.gp
	gp.atomicstatus.Store(_Gdead)
	gp.stktopsp = gp.stack.hi - unsafe.Sizeof(uintptr(0))
	gp.sched = gobuf{pc: 1, g: gp.guintptr()}
}

// Exercise invalid transitions in a subprocess. The descriptor stays
// private to the test and never becomes runnable.
func (s *OwnershipTestStack) InvalidLifetime(kind string, data []byte) {
	gp := &s.gp
	switch kind {
	case "allocate twice":
		s.Alloc()
		return
	case "release twice":
		s.Free()
	case "stale sp", "stale pc", "stale g", "stale ctxt", "stale lr", "stale bp":
		s.Free()
		switch kind {
		case "stale sp":
			gp.sched.sp = 1
		case "stale pc":
			gp.sched.pc = 1
		case "stale g":
			gp.sched.g = gp.guintptr()
		case "stale ctxt":
			gp.sched.ctxt = unsafe.Pointer(s)
		case "stale lr":
			gp.sched.lr = 1
		case "stale bp":
			gp.sched.bp = 1
		}
		s.Alloc()
		return
	case "allocate on user stack":
		s.Free()
		ownershipStackAlloc(gp)
		return
	case "allocate attached":
		s.Free()
		systemstack(func() {
			gp.m = getg().m
			ownershipStackAlloc(gp)
		})
		return
	case "allocate dead":
		s.Free()
		gp.atomicstatus.Store(_Gdead)
		s.Alloc()
		return
	case "runnable":
		gp.atomicstatus.Store(_Grunnable)
	case "running":
		gp.atomicstatus.Store(_Grunning)
	case "dead with resume SP":
		gp.atomicstatus.Store(_Gdead)
		gp.sched.sp = gp.stack.hi - 8
	case "idle with saved BP":
		gp.sched.bp = gp.stack.hi - 8
	case "parked":
		gp.atomicstatus.Store(_Gwaiting)
	case "scan":
		gp.atomicstatus.Store(_Gscanwaiting)
	case "live context":
		gp.sched.ctxt = unsafe.Pointer(s)
	case "attached":
		systemstack(func() {
			gp.m = getg().m
			ownershipStackFree(gp)
		})
		return
	case "user stack":
		ownershipStackFree(gp)
		return
	case "waiting":
		gp.waiting = new(sudog)
	case "linked":
		gp.schedlink = gp.guintptr()
	case "deferred call":
		gp._defer = new(_defer)
	case "panic frame":
		// Panic records live on the goroutine's own stack.
		gp._panic = (*_panic)(unsafe.Pointer(unsafe.SliceData(data)))
	case "pending value":
		gp.param = unsafe.Pointer(s)
	case "syscall stack":
		gp.syscallsp = gp.stack.lo
	case "syscall frame":
		gp.syscallbp = gp.stack.lo
	case "wrong extent":
		gp.stack.hi--
	default:
		panic("unknown ownership stack test")
	}
	s.Free()
}

func OwnershipPointerBytes(size uintptr) (got, want uintptr) {
	return ownershipRoundSlice(size, true), roundupsize(size, false)
}

var OwnershipClaimCell = ownershipClaimCell

func OwnershipCellPageCached() bool { return ownershipSpare.Load() != nil }

func OwnershipReplaceCell(cells []*uint64, i int, value *uint64) {
	s := slice{unsafe.Pointer(unsafe.SliceData(cells)), len(cells), cap(cells)}
	ownershipReplacePointer(s, i, (*notInHeap)(unsafe.Pointer(value)), unsafe.Sizeof(*value))
}

func OwnershipTakeCell(cells []*uint64) *uint64 {
	s := slice{unsafe.Pointer(unsafe.SliceData(cells)), len(cells), cap(cells)}
	return (*uint64)(unsafe.Pointer(ownershipTakePointer(s)))
}

var OwnershipFloat32Bits = ownershipFloat32Bits
var OwnershipFloat64Bits = ownershipFloat64Bits
var OwnershipFloat32Value = ownershipFloat32Value
var OwnershipFloat64Value = ownershipFloat64Value

func OwnershipTakeString(b []byte, base unsafe.Pointer, n uintptr) (string, unsafe.Pointer, uintptr) {
	record := ownershipSliceStorage{(*notInHeap)(base), n}
	s := ownershipTakeString(b, &record)
	return s, unsafe.Pointer(record.base), record.bytes
}

// OwnershipTestStackPool enables reuse for detached stacks in this test.
// Only the calling test may allocate and retire stacks until cleanup.
func OwnershipTestStackPool(depth uintptr) (int, func()) {
	ownershipStackSizes.workerClear = depth
	ownershipIdleStacks.active = true
	return len(ownershipIdleStacks.stack), func() {
		systemstack(func() { ownershipCycleStacks(false) })
		ownershipStackSizes.workerClear = ownershipStackSizes.worker.initial
	}
}

func OwnershipExtendStacks(base, size, slot uintptr) (uintptr, uintptr, bool) {
	r := ownershipStackRange{base, size}
	ok := r.extend(slot, ownershipStackStride)
	return r.base, r.size, ok
}

// Model a cancellation while only part of a run has been dispatched.
// Flush the detached stacks before the reserved tail, as on main's
// resumption followed by process shutdown.
func OwnershipCancelStacks(width, n int, interleaved bool) bool {
	const maxSlots = ownershipStackRunBytes / ownershipStackStride
	if width < 2 || width > maxSlots || n < 1 || n > width {
		return false
	}
	// A partial run can only follow a successful full reservation.
	r := ownershipStackRun{queued: uint64(width), wide: width < maxSlots}
	var slots [maxSlots]uintptr
	for i := 0; i < n; i++ {
		p := ownershipTakeFixedStack(&r, ownershipStackStride)
		if p == nil {
			return false
		}
		r.queued--
		*(*byte)(p) = byte(i)
		slots[i] = uintptr(p) - ownershipStackStride/2
	}
	for i := 0; i < n; i++ {
		j := i
		if interleaved {
			j = i / 2
			if i%2 != 0 {
				j += (n + 1) / 2
			}
		}
		ownershipRetireFixedStack(&r, slots[j], ownershipStackStride)
	}
	ownershipFlushStacks(&r, false)
	ok := r.retired == (ownershipStackRange{}) && r.alternate == (ownershipStackRange{}) && r.unused == uintptr(width-n)*ownershipStackStride && (r.next == nil) == (r.unused == 0)
	ownershipFlushStacks(&r, true)
	return ok && r.next == nil && r.unused == 0 && r.retired == (ownershipStackRange{}) && r.alternate == (ownershipStackRange{})
}

func OwnershipStackGuard(initial, step uintptr) uintptr {
	return ownershipStackGuard(ownershipStackBudget{initial: initial, step: step})
}

func OwnershipStackRetain(size, used, initial, step uintptr) uintptr {
	return ownershipStackRetain(size, used, ownershipStackBudget{initial: initial, step: step, limit: ownershipabi.MaxStackGrowth})
}

// Model a suspended worker in the caller's private mapping. Return the
// new low address only if both guards agree with the remaining stack.
func (s *OwnershipTestStack) Shrink(mem []byte, used, initial, step uintptr) uintptr {
	gp := &s.gp
	lo := uintptr(unsafe.Pointer(&mem[0]))
	gp.stack = stack{lo: lo, hi: lo + uintptr(len(mem))}
	gp.sched.sp = gp.stack.hi - used
	gp.atomicstatus.Store(_Grunnable)
	systemstack(func() {
		old := ownershipStackSizes.worker
		ownershipStackSizes.worker = ownershipStackBudget{initial: initial, step: step, limit: ownershipabi.MaxStackGrowth}
		ownershipShrinkStack(gp)
		ownershipStackSizes.worker = old
	})
	if gp.stackguard0 != gp.stack.lo+stackGuard || gp.stackguard1 != gp.stack.lo+step ||
		gp.stack.hi != lo+uintptr(len(mem)) || gp.sched.sp != gp.stack.hi-used {
		return 0
	}
	return gp.stack.lo
}

// The checked runtime can wait in a raw futex. Tests run under the
// ordinary scheduler, which must be able to stop the world while the
// waiter sleeps. Give up the P before a potentially blocking call.
// Both lock routines are nosplit and use only atomics and futex.
func OwnershipRWMutexRLock(state *uint32, try bool) bool {
	if try {
		return ownershipRWMutexRLock(state, true)
	}
	entersyscallblock()
	ok := ownershipRWMutexRLock(state, false)
	exitsyscall()
	return ok
}

func OwnershipRWMutexLock(state *uint32, try bool) bool {
	if try {
		return ownershipRWMutexLock(state, true)
	}
	entersyscallblock()
	ok := ownershipRWMutexLock(state, false)
	exitsyscall()
	return ok
}

var OwnershipRWMutexRUnlock = ownershipRWMutexRUnlock
var OwnershipRWMutexUnlock = ownershipRWMutexUnlock

const OwnershipWriter = ownershipWriter
const OwnershipWaiters = ownershipWaiters

// OwnershipTestStackRun uses the same reservation and retirement
// operations as the scheduler, without publishing a worker.
type OwnershipTestStackRun struct{ run ownershipStackRun }

func (s *OwnershipTestStackRun) Queue(n int) { s.run.queued += uint64(n) }

func (s *OwnershipTestStackRun) Take() []byte {
	if s.run.queued == 0 {
		return nil
	}
	p := ownershipTakeFixedStack(&s.run, ownershipStackStride)
	if p == nil {
		return nil
	}
	s.run.queued--
	return unsafe.Slice((*byte)(p), ownershipStackStride/2)
}

func (s *OwnershipTestStackRun) Retire(b []byte) {
	ownershipRetireFixedStack(&s.run, uintptr(unsafe.Pointer(&b[0]))-ownershipStackStride/2, ownershipStackStride)
}

func (s *OwnershipTestStackRun) Finish() {
	ownershipFlushStacks(&s.run, true)
}

// Exercise range selection with synthetic addresses, without touching
// the page contents or using the scheduler's own reservation.
func OwnershipPopRetired(queued uint64, unused, first, second uintptr, high []uintptr) (uintptr, uintptr, uintptr, uintptr) {
	const stride = ownershipStackStride
	r := ownershipStackRun{wide: true, queued: queued, unused: unused * stride}
	if first > 0 {
		r.retired = ownershipStackRange{stride, first * stride}
	}
	if second > 0 {
		r.alternate = ownershipStackRange{2 * ownershipStackRunBytes, second * stride}
	}
	for i := range high {
		hi := r.popRetired(stride)
		if hi == 0 {
			break
		}
		high[i] = hi
		r.queued--
	}
	return r.retired.base, r.retired.size, r.alternate.base, r.alternate.size
}

func OwnershipReturnSlice(p unsafe.Pointer, size uintptr, length, capacity int, width uintptr) (unsafe.Pointer, int, int) {
	rec := ownershipSliceStorage{(*notInHeap)(p), size}
	s := ownershipReturnSlice(slice{p, length, capacity}, &rec, width)
	return s.array, s.len, s.cap
}

func OwnershipDropRows(rows [][]byte) {
	ownershipDropRows(*(*slice)(unsafe.Pointer(&rows)), 1)
}
