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
// # Limits
//
//   - A timer and its channel leak. The runtime still uses them when the program
//     no longer does: a stopped timer stays in the heap of its P for a while, and
//     the function that runs a timer unlocks it after it has woken the receiver.
//     So ownrelease ignores them. See ownhold.
//   - Any other channel has a similar problem, but ownrelease accepts it. The M
//     that unlocks a mutex may look at it once more, to wake another M (see
//     unlock2Wake). If the other goroutines finish with the channel and release
//     it in the meantime, that M finds something else there.
//   - Some calls leave objects behind that the program has no pointer to, such as
//     iter.Pull and AddCleanup.
//   - A cgo call panics if it needs to know whether an object contains pointers.
//     That is so if the argument is an unsafe.Pointer, unless it is written as a
//     conversion of the address of an element, even if the object has none.

package runtime

import (
	"internal/goexperiment"
	"internal/runtime/atomic"
	"internal/runtime/gc"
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
// Compiled code calls it on the stack of a user goroutine.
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
	if bits := ownkeptbits(s); bits != nil {
		if b, mask := bits.bitp(i); atomic.Load8(b)&mask != 0 {
			ownignore(sys.GetCallerPC(), ownIgnoredKept)
			return
		}
	}

	p = unsafe.Pointer(s.base() + i*s.elemsize)
	if s.specials != nil || s.getPinnerBits() != nil {
		ownfreespecials(s, p)
	}
	if traceAllocFreeEnabled() {
		trace := traceAcquire()
		if trace.ok() {
			trace.HeapObjectFree(uintptr(p))
			traceRelease(trace)
		}
	}
	if debug.clobberfree != 0 {
		clobberfree(p, s.elemsize)
	}
	ownfree(p, s.elemsize)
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
// may be a record that existed at the time of ownkeepall.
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

// ownhold makes ownrelease ignore an object from mallocgc that the runtime may
// use after the program has released it. Unlike permanent memory, this is a leak,
// so ownlive counts the object.
func ownhold(p unsafe.Pointer) {
	if s := spanOf(uintptr(p)); s != nil && isown(s) {
		ownsetkept(s, s.objIndex(uintptr(p)))
	}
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

// ownallocated returns the number and size of all objects other than records.
// The world must be stopped.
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
	return objects, bytes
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
