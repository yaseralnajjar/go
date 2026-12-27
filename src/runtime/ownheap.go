// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap

// A heap whose objects are released one by one.
//
// If ownheap is set, mallocgc takes the memory for new, make, append and so on
// from ownalloc, and ownrelease gives an object back. Each allocation is an
// object of its own. There is no tiny allocator, since what shares a block
// cannot be released separately. Nothing records where an object has pointers.
//
// # Permanent memory
//
// Some memory is never released, and ownrelease ignores it:
//
//   - What the runtime allocates for itself on a system stack. It comes from
//     the ordinary heap, as does everything before there is a P. An M must be
//     allocated this way (see allocm).
//   - What the runtime allocates for itself on the stack of a user goroutine
//     and marks by ownkeep.
//   - All objects that exist when package initialization is done. See
//     ownkeepall.
//
// The caller of ownrelease need not know whether it has such memory, static
// data, or a variable on its stack. This depends on sizes and values that are
// only known at run time. For example, converting an integer to an interface
// may allocate, or return the address of a constant.
//
// # Detecting bad releases
//
// ownrelease throws if the address belonged to an object and does not now. It
// cannot detect a second release of an object if the memory is in use as another
// object, or as a variable in a live frame of the same goroutine. It counts what
// it ignores by call site, to help find the latter. Also, if the memory becomes
// part of a stack, a stale pointer in that stack changes when the stack moves.
//
// An object that something else in the runtime refers to must not be released.
// So ownrelease throws if it is pinned, or has a finalizer, a cleanup or a weak
// pointer. As in any runtime without a collector, finalizers and cleanups never
// run, and weak pointers never become nil.
//
// # Channels and timers
//
// When the program is done with a channel or a timer, the runtime may not be.
// So ownrelease only marks it. It is idle when nothing leads to it any more:
//
//   - A channel is idle if its wait queues are empty. A goroutine that waits in
//     a select stays in the queues of the other channels until it runs again.
//     Whoever takes a sudog out of a queue also clears its pointer to the
//     channel (see ownunlink), and a goroutine that wakes up looks at a channel
//     only if its sudog still has the pointer.
//   - A timer is idle if it is not in a heap, and no goroutine is blocked on its
//     channel. The function of a released timer still runs.
//
// Even then, an M may still be about to look at the object once more. It may be
// in unlock2Wake, which reads a mutex after giving it up to see whether to wake
// another M, or in unlockAndRun, or between reading a sudog's pointer to a
// channel and locking that. Such an M has a P, and does not reach a safe point
// before it is done. So the memory is free when all Ps have been at a safe point
// after the object became idle. forEachP brings that about, once for each
// ownWaitLimit bytes of idle objects. See ownretire and ownreclaim.
//
// # Maps
//
// A map consists of several objects. ownreleasemap releases all of them, for
// which it needs the type of the map. ownrelease does not know what a map is, and
// releases only its header. See internal/runtime/maps/own.go for what happens to
// memory that a map no longer uses.
//
// # Locks
//
// A goroutine that locks a sync.Mutex may be the last one to use the object that
// the mutex is part of, and release it. The one that has unlocked it may then
// still be in Unlock, but no longer accesses the object. The same goes for
// RWMutex, Cond, WaitGroup and Pool:
//
//   - The last access is the step that lets others go on. It may be the atomic
//     operation in semrelease, since dequeue only compares the address after it.
//     If the memory is in use as another semaphore by then, at worst a goroutine
//     wakes up and waits again.
//   - Mutex keeps others out until then (see internal/sync). So does RWMutex,
//     except if another writer waits in Lock. That one uses the object until
//     Unlock is done (see sync).
//   - A Cond contains a mutex of the runtime. unlock2Wake may read it after giving
//     it up. So notifyList uses a mutex that is not part of an object instead.
//
// This does not make a sync.Once or a sync.Map a proof that others are done with
// an object. Do unlocks a mutex after other calls of Do may have returned, and
// so does Store after a Load may have found the value.
//
// # Limits
//
//   - The channel of a timer and the timer itself refer to each other. Each has
//     to be released, and neither becomes free before both are.
//   - A channel on which a goroutine is blocked must not be released. If it is,
//     it leaks. The released timers that are still in the heap of a synctest
//     bubble when synctest.Run returns leak, like the record of the bubble.
//   - Some calls leave objects behind that the program has no pointer to, such as
//     iter.Pull and AddCleanup.
//   - A cgo call panics if it needs to know whether an object contains pointers.
//     That is so if the argument is an unsafe.Pointer, unless it is written as a
//     conversion of the address of an element, even if the object has none.

package runtime

import (
	"internal/abi"
	"internal/goexperiment"
	"internal/runtime/atomic"
	"internal/runtime/gc"
	"internal/runtime/maps"
	"internal/runtime/sys"
	"unsafe"
)

// ownheap reports whether mallocgc allocates objects that can be released.
const ownheap = true

// ownHeapStats counts objects. An object is live in the program if it is
// allocated, and neither a record of the runtime nor permanent.
var ownHeapStats struct {
	large     atomic.Int64 // objects that have their own span
	records   atomic.Int64 // objects from newrecord
	kept      atomic.Int64 // permanent objects other than records
	keptBytes atomic.Int64
}

// ownCounts counts the small objects that a P has allocated and freed since it
// has last added them to memstats.heapStats, by size class.
type ownCounts [gc.NumSizeClasses]struct{ allocs, frees uint64 }

// isown reports whether s holds objects from ownalloc.
//
//go:nosplit
func isown(s *mspan) bool {
	return s.state.get() == mSpanManual && s.nelems != 0
}

// ownmalloc implements mallocgc. It returns nil if the caller must use the
// ordinary heap.
func ownmalloc(size uintptr, typ *_type) unsafe.Pointer {
	gp := getg()
	if gp != gp.m.curg {
		return nil
	}

	if debug.malloc {
		if p := preMallocgcDebug(size, typ); p != nil {
			return p
		}
	}

	total := size
	if asanenabled {
		total += redZoneSize(size)
	}
	p := ownalloc(total)
	elemsize := alignUp(total, pageSize)
	if total <= gc.MaxSmallSize {
		elemsize = uintptr(gc.SizeClassToSize[ownclass(total)])
	}
	if asanenabled {
		asanpoison(add(p, size), elemsize-size)
	}
	if goexperiment.RuntimeSecret && gp.secret > 0 {
		addSecret(p, size)
	}

	mp := acquirem()
	c := getMCache(mp)
	c.nextSample -= int64(elemsize)
	if c.nextSample < 0 || MemProfileRate != c.memProfRate {
		profilealloc(mp, p, elemsize)
	}
	releasem(mp)

	if debug.malloc {
		postMallocgcDebug(p, elemsize, typ)
	}
	return p
}

// ownrelease releases the object that p points into. It does nothing if p is
// nil or points to memory that need not be released.
//
// Compiled code calls it on the stack of a user goroutine. It may block if the
// object is a channel or a timer, unless preemption is disabled.
//
//go:linkname ownrelease
func ownrelease(p unsafe.Pointer) {
	s := spanOf(uintptr(p))
	if s == nil {
		return // nil or static data
	}
	if !isown(s) || uintptr(p) < s.base() || uintptr(p) >= s.limit {
		// Do this here, since a call may move the stack.
		inFrame := sys.GetCallerSP() <= uintptr(p) && uintptr(p) < getg().stack.hi
		ownnotobject(p, s, inFrame, sys.GetCallerPC())
		return
	}
	i := s.objIndex(uintptr(p))
	if ownispermanent(s, i) {
		ownignore(sys.GetCallerPC(), ownIgnoredKept)
		return
	}

	p = unsafe.Pointer(s.base() + i*s.elemsize)
	if s.specials != nil || s.getPinnerBits() != nil {
		ownfreespecials(s, p)
	}
	if s.elemsize >= ownMinMarked {
		if word, shift := s.ownmark(i); atomic.Load(word)>>shift&ownReleased != 0 {
			mark := atomic.Or32(word, ownReleased<<shift) >> shift & ownReleased
			ownreleasemarked(p, s.elemsize, mark)
			return
		}
	}
	ownfreeobject(p, s.elemsize)
}

// ownreleasemap releases a map of type t, including its tables. If the map is
// permanent, so is what it has allocated since then. m may also be a variable in
// a frame of the caller, since its tables may be in the heap nevertheless.
//
// If m is an object that the runtime has not made as a map, such as a copy of the
// header of another one, only that object is released.
//
// What the keys and elements of the map refer to is not released.
//
//go:linkname ownreleasemap
func ownreleasemap(t *abi.MapType, m *maps.Map) {
	p := unsafe.Pointer(m)
	s := spanOf(uintptr(p))
	if s == nil {
		return // nil or static data
	}
	if !isown(s) || uintptr(p) < s.base() || uintptr(p) >= s.limit {
		if sys.GetCallerSP() <= uintptr(p) && uintptr(p) < getg().stack.hi {
			maps.Release(t, m)
			return
		}
		ownnotobject(p, s, false, sys.GetCallerPC())
		return
	}
	i := s.objIndex(uintptr(p))
	if ownispermanent(s, i) {
		ownignore(sys.GetCallerPC(), ownIgnoredKept)
		return
	}
	if uintptr(p) != s.base()+i*s.elemsize || !maps.OwnsTables(m, s.elemsize) {
		ownrelease(p)
		return
	}
	// Release m first. That throws if it has been released before, and its
	// tables may belong to somebody else by now.
	h := *m
	ownrelease(p)
	maps.Release(t, &h)
}

// ownreleaseany releases what the interface value x refers to.
//
//go:linkname ownreleaseany
func ownreleaseany(x any) {
	e := efaceOf(&x)
	t := e._type
	if t == nil {
		return
	}
	for t.IsDirectIface() {
		// The value is a pointer, or contains nothing but one.
		switch t.Kind() {
		case abi.Map:
			ownreleasemap((*abi.MapType)(unsafe.Pointer(t)), (*maps.Map)(e.data))
			return
		case abi.Array:
			t = (*arraytype)(unsafe.Pointer(t)).Elem
			continue
		case abi.Struct:
			for _, f := range (*structtype)(unsafe.Pointer(t)).Fields {
				if f.Typ.Size_ != 0 {
					t = f.Typ
					break
				}
			}
			continue
		}
		break
	}
	ownrelease(e.data)
}

// An ownG is what a goroutine knows about storage with an owner.
type ownG struct {
	closure *funcval // to release when the goroutine ends

	// See ownhand.
	hand   uint64
	handPC uintptr
}

// ownhand notes which results of the function with the entry address pc are new
// storage that the caller has to release: result word i if bit i of mask is set.
// The function calls it last of all before it returns. The other words refer to
// older storage, or the function does not know who has to release it.
//
// The compiler adds the call to functions that return new storage only in some
// cases, and calls owntaken after a call of such a function. A caller cannot be
// sure that the callee does its part. The linker may have chosen a copy of a
// generic function from a package that is compiled without releases. That is why
// the address is there, too.
//
//go:linkname ownhand
func ownhand(mask uint64, pc uintptr) {
	gp := getg()
	gp.own.hand, gp.own.handPC = mask, pc
}

// owntaken returns the mask from the call that has just returned, if that was a
// call of the function with the entry address pc. If that function does not call
// ownhand, the result is 0.
//
// There is no need to clear the mask. A function calls ownhand each time it
// returns or not at all, since a program has only one copy of it. So if the
// address is the same, the mask is from the latest call.
//
//go:linkname owntaken
func owntaken(pc uintptr) (mask uint64) {
	if gp := getg(); gp.own.handPC == pc {
		return gp.own.hand
	}
	return 0
}

// ownnewproc is newproc for a function value that nothing else refers to. The
// new goroutine releases it when it ends, however that happens, but not what it
// refers to: until then the code of fn may load captured variables from it.
//
// The compiler turns a go statement with a closure of its own into a call to
// this.
//
//go:linkname ownnewproc
func ownnewproc(fn *funcval) {
	gp := getg()
	pc := sys.GetCallerPC()
	systemstack(func() {
		newg := newproc1(fn, gp, pc, false, waitReasonZero)
		newg.own.closure = fn

		pp := getg().m.p.ptr()
		runqput(pp, newg, true)

		if mainStarted {
			wakep()
		}
	})
}

// ownendproc releases what the calling goroutine has to release, since it ends.
func ownendproc() {
	gp := getg()
	fn := gp.own.closure
	gp.own.closure = nil // the next goroutine may use the same g
	ownrelease(unsafe.Pointer(fn))
}

// ownisobject reports whether p points to memory from ownalloc.
//
//go:linkname ownisobject
func ownisobject(p unsafe.Pointer) bool {
	s := spanOf(uintptr(p))
	return s != nil && isown(s) && s.base() <= uintptr(p) && uintptr(p) < s.limit
}

// ownsame reports whether p and q point into the same object. It is false
// if p is nil, and for different pointers to memory that is not from ownalloc.
//
//go:linkname ownsame
func ownsame(p, q unsafe.Pointer) bool {
	if p == q {
		return p != nil
	}
	s := spanOf(uintptr(p))
	if s == nil || !isown(s) || uintptr(p) < s.base() || uintptr(p) >= s.limit ||
		uintptr(q) < s.base() || uintptr(q) >= s.limit {
		return false
	}
	return s.objIndex(uintptr(p)) == s.objIndex(uintptr(q))
}

// ownfreeobject frees the object at p.
func ownfreeobject(p unsafe.Pointer, size uintptr) {
	if traceAllocFreeEnabled() {
		trace := traceAcquire()
		if trace.ok() {
			trace.HeapObjectFree(uintptr(p))
			traceRelease(trace)
		}
	}
	if debug.clobberfree != 0 {
		clobberfree(p, size)
	}
	ownfree(p, size)
}

// ownnotobject handles a release of p, which is in the address space of the
// heap, but not in an object from ownalloc. s is the result of spanOf, and
// inFrame reports whether p is in a live frame of the calling goroutine.
func ownnotobject(p unsafe.Pointer, s *mspan, inFrame bool, pc uintptr) {
	inSpan := s.base() <= uintptr(p) && uintptr(p) < s.limit
	switch state := s.state.get(); {
	case inFrame:
		ownignore(pc, ownIgnoredStack)
	case state == mSpanInUse && inSpan:
		ownignore(pc, ownIgnoredHeap)
	case state == mSpanManual && inSpan:
		// Nothing owns a variable on another stack, or in a frame that has
		// returned. So this was an object, and has been released.
		ownbadrelease(p, "ownrelease: memory belongs to a stack")
	default:
		ownbadrelease(p, "ownrelease: not an allocated object")
	}
}

// ownfreespecials frees the special records of the object at p in s. It throws
// if one of them, or a pin, means that the object is still in use.
func ownfreespecials(s *mspan, p unsafe.Pointer) {
	if isPinned(p) {
		ownbadrelease(p, "ownrelease: object is pinned")
	}

	var list *special
	start := uintptr(p) - s.base()
	mp := acquirem()
	lock(&s.speciallock)
	iter := newSpecialsIter(s)
	for iter.valid() && iter.s.offset < start {
		iter.next()
	}
	for iter.valid() && iter.s.offset < start+s.elemsize {
		switch iter.s.kind {
		case _KindSpecialFinalizer:
			ownbadrelease(p, "ownrelease: object has a finalizer")
		case _KindSpecialCleanup:
			ownbadrelease(p, "ownrelease: object has a cleanup")
		case _KindSpecialWeakHandle:
			ownbadrelease(p, "ownrelease: object has a weak pointer")
		}
		sp := iter.unlinkAndNext()
		sp.next = list
		list = sp
	}
	if s.specials == nil {
		spanHasNoSpecials(s)
	}
	unlock(&s.speciallock)
	releasem(mp)

	for list != nil {
		sp := list
		list = sp.next
		freeSpecial(sp, unsafe.Pointer(s.base()+sp.offset), s.elemsize)
	}
}

// ownbadrelease reports an invalid release.
func ownbadrelease(p unsafe.Pointer, msg string) {
	print("runtime: ownrelease(", p, ")")
	if s := spanOf(uintptr(p)); s != nil {
		print(": span ", hex(s.base()), " to ", hex(s.limit), ", ", mSpanStateNames[s.state.get()], ", element size ", s.elemsize)
	}
	print("\n")
	throw(msg)
}

// ownkeptbits returns the bitmap of the permanent objects in s, or nil if there
// are none. Manually-managed spans do not otherwise use allocBits.
func ownkeptbits(s *mspan) *gcBits {
	return (*gcBits)(atomic.Loadp(unsafe.Pointer(&s.allocBits)))
}

// ownispermanent reports whether object i of s is permanent.
func ownispermanent(s *mspan, i uintptr) bool {
	bits := ownkeptbits(s)
	if bits == nil {
		return false
	}
	b, mask := bits.bitp(i)
	return atomic.Load8(b)&mask != 0
}

// ownsetkept marks object i of s as permanent. It reports whether it was not.
func ownsetkept(s *mspan, i uintptr) bool {
	bits := ownkeptbits(s)
	if bits == nil {
		// Without GC cycles, nothing reuses this memory. The span will
		// never be freed either, unless this is a record of the runtime.
		bits = newMarkBits(uintptr(s.nelems))
		if !atomic.Casp1((*unsafe.Pointer)(unsafe.Pointer(&s.allocBits)), nil, unsafe.Pointer(bits)) {
			bits = ownkeptbits(s)
		}
	}
	b, mask := bits.bitp(i)
	if atomic.Load8(b)&mask != 0 {
		return false
	}
	atomic.Or8(b, mask)
	return true
}

// ownclearkept marks object i of s, which is being freed, as not permanent. It
// may be a record that existed at the time of ownkeepall, or a channel or timer
// that had been released but was not yet free.
func ownclearkept(s *mspan, i uintptr) {
	if bits := ownkeptbits(s); bits != nil {
		b, mask := bits.bitp(i)
		atomic.And8(b, ^mask)
	}
}

// ownkeep marks an object from mallocgc as permanent. The runtime calls it for
// an object that it keeps for itself, before any other goroutine can see it.
func ownkeep(p unsafe.Pointer) {
	s := spanOf(uintptr(p))
	if s == nil || !isown(s) {
		return // allocated on a system stack
	}
	mp := acquirem() // for ownlive
	if ownsetkept(s, s.objIndex(uintptr(p))) {
		ownHeapStats.kept.Add(1)
		ownHeapStats.keptBytes.Add(int64(s.elemsize))
	}
	releasem(mp)
}

// ownkeepall marks all objects that exist as permanent. It is called when the
// packages have been initialized. An initializer allocates a bounded amount of
// memory, and most of that is in use until the program exits.
//
// A goroutine started by an initializer may still release such an object, which
// has no effect.
func ownkeepall() {
	stw := stopTheWorld(stwReadMemStats)
	systemstack(func() {
		for _, s := range mheap_.allspans {
			if !isown(s) {
				continue
			}
			for i := range uintptr(s.nelems) {
				if word, bit := s.ownbit(i); atomic.Load64(word)&bit != 0 {
					ownsetkept(s, i)
				}
			}
		}
		objects, bytes := ownallocated()
		ownHeapStats.kept.Store(objects)
		ownHeapStats.keptBytes.Store(bytes)
	})
	startTheWorld(stw)
}

// ownallocated returns the number and size of all objects, other than records
// and those that have been released and are not yet free. The world must be
// stopped.
func ownallocated() (objects, bytes int64) {
	assertWorldStopped()
	for class := range ownCentrals {
		n := int64(ownCentrals[class].out)
		if t := ownCaches.table.Load(); t != nil {
			for _, c := range *t {
				if c != nil {
					n -= int64(c.list[class].n)
				}
			}
		}
		objects += n
		bytes += n * int64(gc.SizeClassToSize[class])
	}
	objects += ownHeapStats.large.Load() - ownHeapStats.records.Load()
	bytes += int64(ownLargeBytes.Load() - ownRecordBytes.Load())
	waiting, waitingBytes := ownwaitcount()
	return objects - waiting, bytes - waitingBytes
}

// ownlive returns the number of live objects in the program, and their size
// including rounding. It stops the world.
//
//go:linkname ownlive
func ownlive() (objects, bytes int64) {
	stw := stopTheWorld(stwReadMemStats)
	systemstack(func() {
		objects, bytes = ownallocated()
	})
	objects -= ownHeapStats.kept.Load()
	bytes -= ownHeapStats.keptBytes.Load()
	startTheWorld(stw)
	return objects, bytes
}

// ownkept returns the number and size of the permanent objects. Apart from the
// records that belong to the runtime, that is what ownkeepall has found.
//
//go:linkname ownkept
func ownkept() (objects, bytes int64) {
	return ownHeapStats.kept.Load(), ownHeapStats.keptBytes.Load()
}

// The mark of an object tells ownrelease what it has to know about it.
const (
	_           = iota // nothing but its size
	ownChan            // it is an hchan
	ownTimer           // it is a timeTimer
	ownReleased        // it is one of these, and has been released
)

// ownMinMarked is the minimum size of an object with a mark. A span has at most
// as many objects of this size as there is room for marks.
const ownMinMarked = 2 * pageSize / (8 * unsafe.Sizeof(addrRange{}))

// ownmark returns the location of the mark of object i of s, whose objects have
// at least ownMinMarked bytes. It must be accessed atomically. Only the chunks
// of user arenas use userArenaChunkFree otherwise.
func (s *mspan) ownmark(i uintptr) (word *uint32, shift uintptr) {
	return (*uint32)(add(unsafe.Pointer(&s.userArenaChunkFree), i/16*4)), i % 16 * 2
}

// ownsetmark marks a new object from mallocgc.
func ownsetmark(p unsafe.Pointer, mark uint32) {
	s := spanOf(uintptr(p))
	if s == nil || !isown(s) {
		return // allocated on a system stack
	}
	word, shift := s.ownmark(s.objIndex(uintptr(p)))
	atomic.Or32(word, mark<<shift)
}

// ownchanmem returns the size of the buffer to allocate for a channel that
// needs mem bytes, so that the object is large enough for a mark.
func ownchanmem(mem uintptr) uintptr {
	if size := hchanSize + mem; size < ownMinMarked {
		return mem + ownMinMarked - size
	}
	return mem
}

func ownmarkchan(c *hchan) { ownsetmark(unsafe.Pointer(c), ownChan) }

// ownnewtimer allocates a timeTimer.
func ownnewtimer() *timeTimer {
	p := mallocgc(max(unsafe.Sizeof(timeTimer{}), ownMinMarked), nil, true)
	ownsetmark(p, ownTimer)
	return (*timeTimer)(p)
}

// An ownWait is what a P knows about objects that have been released and are
// not yet free.
type ownWait struct {
	objects, bytes int64       // released less freed on this P, so it may be negative
	idle           ownWaitList // idle objects that are not yet in ownWaiting
}

// An ownWaitList is a list of idle objects. It is linked through their first
// words, which an M that looks at an idle object once more does not use.
type ownWaitList struct {
	head, tail gclinkptr
	bytes      int64
}

func (l *ownWaitList) push(p unsafe.Pointer, size uintptr) {
	x := gclinkptr(p)
	x.ptr().next = l.head
	l.head = x
	if l.tail == 0 {
		l.tail = x
	}
	l.bytes += int64(size)
}

const (
	ownWaitBatch  = 8 << 10 // bytes in the list of a P before it goes to ownWaiting
	ownWaitLimit  = 1 << 20 // bytes in ownWaiting before a release frees them
	ownMaxZombies = 64      // stopped timers in a heap that a release leaves there
)

// ownWaiting has the idle objects of all Ps.
//
// If there are ownWaitLimit bytes, whoever releases a channel or timer next
// calls ownreclaim. That holds worldsema, so all others that find as many bytes
// again meanwhile wait there. At any time, releases have hence put at most twice
// the limit here, plus one batch for each P and one object for each goroutine
// that is in ownrelease.
//
// Objects that become idle later, or are released while preemption is disabled,
// come on top of that. If a program releases many active timers and then nothing
// more, they all wait for the next trim when they have fired.
var ownWaiting struct {
	lock  mutex // a leaf lock
	list  ownWaitList
	bytes atomic.Int64 // copy of list.bytes, to read without the lock
}

// ownreleasemarked implements ownrelease for an object that had the given mark.
func ownreleasemarked(p unsafe.Pointer, size uintptr, mark uint32) {
	if mark == ownReleased {
		ownbadfree(p, size, "ownfree: double free")
	}
	mp, cache := owncache()
	cache.wait.objects++
	cache.wait.bytes += int64(size)
	releasem(mp)

	if mark == ownTimer {
		(*timeTimer)(p).timer.ownrelease(timerReleased)
	} else if c := (*hchan)(p); c.timer != nil {
		c.timer.ownrelease(timerChanReleased)
	} else {
		lock(&c.lock)
		c.closed |= chanReleased
		if c.recvq.first == nil && c.sendq.first == nil {
			ownretire(p)
		}
		unlock(&c.lock)
	}

	if ownWaiting.bytes.Load() >= ownWaitLimit {
		// Leave it to another release or a trim if the caller must not block.
		if gp := getg(); gp == gp.m.curg && gp.m.locks == 0 {
			ownreclaim(ownWaitLimit)
		}
	}
}

// chanReleased is set in hchan.closed if the channel has been released and does
// not belong to a timer.
const chanReleased = 2

// More bits for timer.state.
const (
	timerReleased     uint8 = 0x10 // the timeTimer has been released
	timerChanReleased uint8 = 0x20 // the channel of the timer has been released
)

// ownrelease sets bit in t.state. If the program can no longer receive from the
// timer's channel, it also stops the timer.
func (t *timer) ownrelease(bit uint8) {
	isChan := t.isChan
	if isChan {
		lock(&t.sendLock)
	}
	t.lock()
	t.state |= bit
	const both = timerReleased | timerChanReleased
	if isChan && t.state&both == both {
		// As in stop.
		if t.state&timerHeaped != 0 {
			t.state |= timerModified
			if t.state&timerZombie == 0 {
				t.state |= timerZombie
				t.ts.zombies.Add(1)
			}
		}
		t.when = 0
		t.seq++
	}
	ts := t.ts
	ownretiretimer(t)
	t.unlock()
	if isChan {
		unlock(&t.sendLock)
	}

	// Usually, the P that has the heap drops the timers that are stopped, but it
	// may not do so for a while. This looks at the whole heap, but only after at
	// least a quarter of it has been stopped.
	if ts != nil && ts.zombies.Load() > max(int32(ts.len.Load()/4), ownMaxZombies) {
		ts.lock()
		ts.adjust(nanotime(), true)
		ts.unlock()
	}
}

// ownretiretimer retires t, and its channel if it has one, if they have been
// released and are idle. It is called when one of these conditions may have
// become true. t must be locked, or the world stopped. The caller may still use
// and unlock t, since it cannot reach a safe point before.
func ownretiretimer(t *timer) {
	all := timerReleased
	if t.isChan {
		all |= timerChanReleased
	}
	if t.state&(all|timerHeaped) != all || t.blocked != 0 {
		return
	}
	t.state &^= timerReleased // not idle again
	if t.isChan {
		ownretire(unsafe.Pointer(t.hchan()))
	}
	ownretire(unsafe.Pointer(uintptr(unsafe.Pointer(t)) - unsafe.Offsetof(timeTimer{}.timer)))
}

// ownretire puts an idle object on the list of those that are free when each P
// has been at a safe point. It may be called where ownfree may be.
func ownretire(p unsafe.Pointer) {
	mp, c := owncache()
	size := spanOfUnchecked(uintptr(p)).elemsize
	c.wait.idle.push(p, size)
	if c.wait.idle.bytes >= ownWaitBatch {
		c.wait.publish()
	}
	releasem(mp)
}

// publish moves the idle objects of a P to ownWaiting. The caller must own w.
func (w *ownWait) publish() {
	l := &w.idle
	if l.head == 0 {
		return
	}
	lock(&ownWaiting.lock)
	l.tail.ptr().next = ownWaiting.list.head
	if ownWaiting.list.tail == 0 {
		ownWaiting.list.tail = l.tail
	}
	ownWaiting.list.head = l.head
	ownWaiting.list.bytes += l.bytes
	ownWaiting.bytes.Store(ownWaiting.list.bytes)
	unlock(&ownWaiting.lock)
	*l = ownWaitList{}
}

// ownreclaim frees the objects in ownWaiting if there are at least limit bytes.
// It reports whether it did. It must be called on a user stack without holding
// any locks, and may block.
func ownreclaim(limit int64) bool {
	semacquire(&worldsema)
	var list ownWaitList
	lock(&ownWaiting.lock)
	if ownWaiting.list.bytes >= limit {
		list = ownWaiting.list
		ownWaiting.list = ownWaitList{}
		ownWaiting.bytes.Store(0)
	}
	unlock(&ownWaiting.lock)
	if list.head != 0 {
		// An M that is about to look at one of these is done with that when its
		// P is at a safe point.
		forEachP(waitReasonFlushProcCaches, func(*p) {})
	}
	for x := list.head; x != 0; {
		next := x.ptr().next
		ownfreewaiting(unsafe.Pointer(x))
		x = next
	}
	// See ownflush.
	mp := acquirem()
	semrelease1(&worldsema, true, 0)
	releasem(mp)
	return list.head != 0
}

// ownfreewaiting frees a channel or timer.
func ownfreewaiting(p unsafe.Pointer) {
	s := spanOfUnchecked(uintptr(p))
	size := s.elemsize
	word, shift := s.ownmark(s.objIndex(uintptr(p)))
	atomic.And32(word, ^(uint32(ownReleased) << shift))
	mp, c := owncache()
	c.wait.objects--
	c.wait.bytes -= int64(size)
	ownfreeobject(p, size)
	releasem(mp)
}

// ownretirewait moves the idle objects of the P with the given ID to ownWaiting.
// The P must be at a safe point.
func ownretirewait(id int32) {
	if t := ownCaches.table.Load(); t != nil && int(id) < len(*t) && (*t)[id] != nil {
		(*t)[id].wait.publish()
	}
}

// ownreclaimall frees all idle objects in ownWaiting, and those of Ps that no
// longer exist. The caller must hold gcsema. See trim.
func ownreclaimall() bool {
	if t := ownCaches.table.Load(); t != nil {
		for id := gomaxprocs; int(id) < len(*t); id++ {
			ownretirewait(id)
		}
	}
	return ownreclaim(0)
}

// owntrimtimers drops the timers that are stopped from the heaps of all Ps. The
// caller must hold gcsema, so that the Ps stay.
func owntrimtimers() {
	for _, pp := range allp {
		if ts := &pp.timers; ts.zombies.Load() != 0 {
			ts.lock()
			ts.adjust(nanotime(), true)
			ts.unlock()
		}
	}
}

// ownunlink is called for a sudog that another goroutine has removed from a
// queue of its channel, after the last use of its element. The channel must
// still be locked. From then on, the goroutine of the sudog does not look at the
// channel, except for that of a timer, which counts the goroutines.
func ownunlink(sg *sudog) {
	if c := sg.c.get(); c.timer == nil {
		sg.c.vp = nil
		atomic.StoreReluintptr(&sg.c.vu, 0)
	}
}

// owndropselects prepares q for dequeue. It does what dequeue does with the
// goroutines in a select that another channel has woken, and also calls
// ownunlink for them. dequeue then returns the first sudog, if any.
func owndropselects(q *waitq) {
	for sg := q.first; sg != nil && sg.isSelect; sg = q.first {
		if sg.g.selectDone.CompareAndSwap(0, 1) {
			sg.isSelect = false // dequeue need not do that again
			return
		}
		q.dequeueSudoG(sg)
		ownunlink(sg)
	}
}

// ownchanof returns the channel of sg, or nil if ownunlink has been called. The
// channel may be locked before the next safe point. After that, the sudog is
// still in a queue only if ownchanof returns the same.
func ownchanof(sg *sudog) *hchan {
	return (*hchan)(unsafe.Pointer(atomic.Loaduintptr(&sg.c.vu)))
}

// ownsudoghi returns the end of the element of sg for findsghi, or 0 if it is
// not in stk or nobody writes to it any more. It reads the pointer to the channel
// only once, since that may be cleared meanwhile.
func ownsudoghi(sg *sudog, stk stack) uintptr {
	if c := ownchanof(sg); c != nil {
		if p := sg.elem.uintptr() + uintptr(c.elemsize); stk.lo <= p && p < stk.hi {
			return p
		}
	}
	return 0
}

// ownlockchan locks the channel of sg for syncadjustsudogs, unless it is lastc,
// the one that was locked last, or there is none. It returns the last one that
// is locked now.
func ownlockchan(sg *sudog, lastc *hchan) *hchan {
	c := ownchanof(sg)
	if c == nil || c == lastc {
		return lastc
	}
	lockWithRank(&c.lock, lockRankHchanLeaf) // See syncadjustsudogs.
	if ownchanof(sg) == nil {
		unlock(&c.lock)
		return lastc
	}
	return c
}

// ownselectdone is the last part of selectgo, after the goroutine was woken. It
// removes the goroutine from the queues it is still in, and returns the index
// of the chosen case, two fields of its sudog, and the size of its element.
//
// Unlike selectgo, it does not lock all channels at the same time. selectDone
// remains set until the goroutine is in none of the queues, so nobody else can
// choose one of its cases.
func ownselectdone(lockorder []uint16, nsends int) (casi int, success bool, releasetime int64, elemsize uintptr) {
	mp := acquirem() // See ownchanof.
	gp := mp.curg
	chosen := (*sudog)(gp.param)
	gp.param = nil

	casi, releasetime = -1, -1
	for _, casei := range lockorder {
		sg := gp.waiting
		if c := ownchanof(sg); c != nil {
			lock(&c.lock)
			if ownchanof(sg) != nil {
				if sg != chosen {
					if int(casei) < nsends {
						c.sendq.dequeueSudoG(sg)
					} else {
						c.recvq.dequeueSudoG(sg)
					}
				}
				if c.timer != nil {
					unblockTimerChan(c)
				} else if c.closed&chanReleased != 0 && c.recvq.first == nil && c.sendq.first == nil {
					ownretire(unsafe.Pointer(c))
				}
			}
			unlock(&c.lock)
		}
		sg.isSelect = false
		sg.elem.set(nil)
		if sg == chosen {
			casi, success, elemsize = int(casei), sg.success, uintptr(sg.ticket)
			if sg.releasetime > 0 {
				releasetime = sg.releasetime
			}
		}
		gp.waiting = sg.waitlink
		sg.waitlink = nil
		sg.ticket = 0
		sg.c.set(nil)
		releaseSudog(sg)
	}
	gp.selectDone.Store(0)
	releasem(mp)
	if casi < 0 {
		throw("selectgo: bad wakeup")
	}
	return casi, success, releasetime, elemsize
}

// ownnotifylock returns the mutex to use instead of the one in a notifyList,
// given the address of its field notify. See Locks at the top of this file. The
// code that holds it does not use semaphores.
func ownnotifylock(notify *uint32) *mutex { return &semtable.rootFor(notify).lock }

// ownwaitcount returns the number and size of the objects that have been
// released and are not yet free. The world must be stopped.
func ownwaitcount() (objects, bytes int64) {
	assertWorldStopped()
	if t := ownCaches.table.Load(); t != nil {
		for _, c := range *t {
			if c != nil {
				objects += c.wait.objects
				bytes += c.wait.bytes
			}
		}
	}
	return objects, bytes
}

// ownwaiting returns the number and size of the channels and timers that have
// been released and are not yet free. It stops the world.
//
//go:linkname ownwaiting
func ownwaiting() (objects, bytes int64) {
	stw := stopTheWorld(stwReadMemStats)
	systemstack(func() {
		objects, bytes = ownwaitcount()
	})
	startTheWorld(stw)
	return objects, bytes
}

// Why ownrelease has ignored an address.
const (
	ownIgnoredStack = iota // variable in a live frame
	ownIgnoredKept         // permanent object
	ownIgnoredHeap         // ordinary heap
	ownIgnoredReasons
)

// ownSites counts the releases that had no effect, by call site and reason. It
// is a hash table with linear probing. The first entry is for the sites for
// which there is no room.
var ownSites [512]struct {
	pc     atomic.Uintptr
	counts [ownIgnoredReasons]atomic.Uint64
}

// ownignore counts a release that has no effect.
func ownignore(pc uintptr, reason int) {
	sites := ownSites[1:]
	for i := range uintptr(len(sites)) {
		site := &sites[(pc+i)%uintptr(len(sites))]
		if site.pc.Load() == pc || site.pc.CompareAndSwap(0, pc) || site.pc.Load() == pc {
			site.counts[reason].Add(1)
			return
		}
	}
	ownSites[0].counts[reason].Add(1)
}

// ownignored calls f for each call site of ownrelease that has released a
// variable on the stack, a permanent object or an object in the ordinary heap,
// with the number of times that it did. The pc is 0 for all sites that are not
// counted separately.
//
//go:linkname ownignored
func ownignored(f func(pc uintptr, stack, kept, heap uint64)) {
	for i := range ownSites {
		site := &ownSites[i]
		stack := site.counts[ownIgnoredStack].Load()
		kept := site.counts[ownIgnoredKept].Load()
		heap := site.counts[ownIgnoredHeap].Load()
		if stack+kept+heap != 0 {
			f(site.pc.Load(), stack, kept, heap)
		}
	}
}

// owncount counts the allocation or release of an object of a small size class.
// The caller must own the cache that c belongs to.
func owncount(c *ownCounts, class uint8, alloc bool) {
	if alloc {
		c[class].allocs++
	} else {
		c[class].frees++
	}
}

// ownflushcounts adds the counts of c for one class to the statistics. The
// caller must own the cache that c belongs to.
func ownflushcounts(c *ownCounts, class uint8) {
	n := &c[class]
	if n.allocs == 0 && n.frees == 0 {
		return
	}
	size := int64(gc.SizeClassToSize[class])
	stats := memstats.heapStats.acquire()
	atomic.Xadd64(&stats.smallAllocCount[class], int64(n.allocs))
	atomic.Xadd64(&stats.smallFreeCount[class], int64(n.frees))
	memstats.heapStats.release()
	gcController.totalAlloc.Add(int64(n.allocs) * size)
	gcController.totalFree.Add(int64(n.frees) * size)
	n.allocs, n.frees = 0, 0
}

// ownflushallcounts adds the counts of all Ps to the statistics. The world must
// be stopped.
func ownflushallcounts() {
	assertWorldStopped()
	if t := ownCaches.table.Load(); t != nil {
		for _, c := range *t {
			if c == nil {
				continue
			}
			for class := range c.counts {
				ownflushcounts(&c.counts, uint8(class))
			}
		}
	}
}

// owncountlarge counts the allocation or release of an object that has its own
// span.
func owncountlarge(size uintptr, alloc bool) {
	stats := memstats.heapStats.acquire()
	if alloc {
		atomic.Xadd64(&stats.largeAlloc, int64(size))
		atomic.Xadd64(&stats.largeAllocCount, 1)
	} else {
		atomic.Xadd64(&stats.largeFree, int64(size))
		atomic.Xadd64(&stats.largeFreeCount, 1)
	}
	memstats.heapStats.release()
	if alloc {
		gcController.totalAlloc.Add(int64(size))
		ownHeapStats.large.Add(1)
	} else {
		gcController.totalFree.Add(int64(size))
		ownHeapStats.large.Add(-1)
	}
}

// owncountrecord adds n to the number of records of the runtime.
func owncountrecord(n int64) {
	ownHeapStats.records.Add(n)
}

// owncountspan makes the statistics show n more bytes of spans as part of the
// heap, instead of as GC work buffers (see ownSpanType).
func owncountspan(n int64) {
	gcController.heapInUse.add(n)
	stats := memstats.heapStats.acquire()
	atomic.Xaddint64(&stats.inHeap, n)
	atomic.Xaddint64(&stats.inWorkBufs, -n)
	memstats.heapStats.release()
}
