// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership || goownership.nogc

// Memory allocator with explicit free, for programs built without a
// garbage collector.
//
// Objects of up to gc.MaxSmallSize bytes are rounded up to a malloc size
// class and carved out of manually-managed spans, one class to a span.
// Free objects move between two levels, as stacks do in stack.go:
//
//	ownCache: a free list per P and class, used without locks
//	ownCentral: per class, the spans that have a free object
//
// A cache that runs empty or overflows exchanges about half its limit
// with the central list, so an object can be freed on any P and memory
// does not pile up where it is freed. A span goes back to the page heap
// as soon as all its objects are in the central list. Larger objects each
// have a span of their own, which goes back when the object is freed.
//
// The allocator retains the cached objects and the free part of every span
// that contains an allocated or cached object. In the worst case each cached
// object is alone in its span, and the caches of one P hold almost 15 MiB.
// A program must therefore call ownflush periodically, which empties them.
//
// # Detecting bad frees
//
// Each span has a bit per object that is set while the object is
// allocated. ownfree clears the bit atomically and throws if it was
// already clear. It also throws if the address is not the start of an
// object in one of this allocator's spans, or if the size belongs to
// another class. It cannot tell a stale pointer from a new one once the
// object has been allocated again at the same address and class.
//
// Nothing keeps the span in place while a second free of an object checks
// it, so the bit it clears may belong to something else by then. ownfree
// repeats the checks afterwards and throws in that case too.
//
// The race detector, msan and asan are told about every object. Valgrind
// only sees the spans.
//
// # Calling context
//
// ownalloc and ownfree may be called on a user stack or the system stack
// by an M that has a P, under the same rules for locks as mheap.allocManual:
// the caller may hold any lock that can be held when acquiring
// mheap_.lock. This is sufficient because
//
//   - A cache is only used between acquirem and releasem. The M cannot
//     lose its P in between, and async preemption does not apply to
//     package runtime. Growing the user stack there is harmless, since
//     it neither releases the P nor allocates with this allocator.
//   - An ownCentral lock is a leaf lock. It is never held while calling
//     into the page heap, and is only acquired on the system stack.
//   - A signal handler can interrupt any of this, so calls on the signal
//     stack throw. So do calls without a P.
//
// There must be no garbage collector running, because a span must not be
// freed during a GC cycle (see mSpanState). A collector also would not
// find pointers stored in these objects.

package runtime

import (
	"internal/cpu"
	"internal/goarch"
	"internal/runtime/atomic"
	"internal/runtime/gc"
	"internal/runtime/sys"
	"unsafe"
)

const (
	// A P caches at most ownCacheObjs free objects of a class, fewer if
	// they would exceed ownCacheBytes, but always at least one.
	ownCacheObjs  = 64
	ownCacheBytes = 16 << 10

	// ownSpanType determines which memory statistic includes the spans.
	//
	// TODO: Add a spanAllocType for these. It needs its own field in
	// heapStatsDelta. For now they are reported as GC work buffers.
	ownSpanType = spanAllocWorkBuf
)

// An ownList is a P's list of free objects of one class.
type ownList struct {
	head  gclinkptr
	n     uint32
	limit uint32
}

// An ownCache holds the free objects cached by a P. Only the M that has
// the P may access it, unless the P is at a safe point (see ownflush).
type ownCache struct {
	_      sys.NotInHeap
	counts ownCounts // if ownheap is set; it comes first since it has size 0 otherwise
	wait   ownWait   // the same
	olds   ownOlds   // if ownclaims is set
	list   [gc.NumSizeClasses]ownList
}

// ownCaches maps the ID of a P to its cache, or nil if the P has not used
// the allocator. A P that is destroyed leaves its cache for the next P
// with the same ID.
//
// The lock protects updates. A lookup does not lock, so a table that is
// replaced by a larger one is never freed. Table sizes double, so all
// earlier tables together are smaller than the current one.
var ownCaches struct {
	lock  mutex
	table atomic.Pointer[[]*ownCache]
}

// An ownCentral holds the spans of one class that have a free object.
type ownCentral struct {
	lock    mutex
	partial mSpanList

	// For statistics.
	spans uint64 // spans of this class, including full ones
	out   uint64 // objects allocated or in a cache
}

var ownCentrals [gc.NumSizeClasses]struct {
	ownCentral
	_ [(cpu.CacheLinePadSize - unsafe.Sizeof(ownCentral{})%cpu.CacheLinePadSize) % cpu.CacheLinePadSize]byte
}

// ownLargeBytes is the size of all spans that hold a single large object.
var ownLargeBytes atomic.Uint64

// ownRecordBytes is the size of all objects from newrecord, including rounding.
var ownRecordBytes atomic.Uint64

// ownalloc returns size bytes of zeroed memory, to be released by ownfree.
//
// The alignment is that of the size class, as for mallocgc. All memory up
// to roundupsize(size, true) is zeroed and available to the caller.
func ownalloc(size uintptr) unsafe.Pointer {
	if size == 0 {
		return unsafe.Pointer(&zerobase)
	}
	if size > gc.MaxSmallSize {
		return ownallocLarge(size)
	}

	class := ownclass(size)
	mp, c := owncache()
	l := &c.list[class]
	if l.head == 0 {
		systemstack(func() {
			if ownheap {
				ownflushcounts(&c.counts, class)
			}
			l.refill(class)
		})
	}
	x := l.head
	l.head = x.ptr().next
	l.n--
	if ownheap {
		owncount(&c.counts, class, true)
	}
	s := spanOfUnchecked(uintptr(x))
	if !owntake(s, s.objIndex(uintptr(x))) {
		throw("ownalloc: free list contains an allocated object")
	}
	releasem(mp)

	p := unsafe.Pointer(x)
	size = uintptr(gc.SizeClassToSize[class])
	owntrackalloc(p, size)
	memclrNoHeapPointers(p, size)
	// As in mallocgc, a racing reader must not see p before the zeros.
	publicationBarrier()
	return p
}

// ownallocLarge implements ownalloc for objects that need their own span.
func ownallocLarge(size uintptr) unsafe.Pointer {
	if size+pageSize < size {
		throw("out of memory")
	}
	npages := alignUp(size, pageSize) / pageSize
	mp, _ := owncache() // for its checks
	var s *mspan
	systemstack(func() {
		s = mheap_.allocManual(npages, ownSpanType)
		if s == nil {
			throw("out of memory")
		}
		s.owninit(npages*pageSize, 1, 0)
		s.allocCount = 1
		s.allocCache = 1
		ownLargeBytes.Add(int64(s.elemsize))
		if ownheap {
			s.userArenaChunkFree = addrRange{} // See ownmark.
			owncountspan(int64(s.elemsize))
			owncountlarge(s.elemsize, true)
		}
		if ownclaims {
			owninitclaims(s)
			owntake(s, 0)
		}
	})
	needzero := s.needzero != 0
	releasem(mp)

	p := unsafe.Pointer(s.base())
	owntrackalloc(p, s.elemsize)
	if needzero {
		memclrNoHeapPointersChunked(s.elemsize, p)
	}
	publicationBarrier()
	return p
}

// ownfree releases memory returned by ownalloc. The size must be in the
// same size class as the size that was allocated. Any goroutine may free
// the object, on any P.
func ownfree(p unsafe.Pointer, size uintptr) {
	if size == 0 {
		if p != unsafe.Pointer(&zerobase) {
			ownbadfree(p, size, "ownfree: not an allocated object")
		}
		return
	}

	var class uint8
	elemsize := alignUp(size, pageSize)
	if size <= gc.MaxSmallSize {
		class = ownclass(size)
		elemsize = uintptr(gc.SizeClassToSize[class])
	}

	mp, c := owncache()
	s, i := ownlookup(p, size, elemsize)
	s.ownclaim(i, p, size, elemsize)
	ownfreed(mp, c, s, i, p, class)
}

// ownfreedead is ownfree for object i of s, which is at p, if ownclaims is set and the
// object is dead. Until it is free, it keeps its span in place, so there is nothing to
// look up.
func ownfreedead(s *mspan, i uintptr, p unsafe.Pointer) {
	var class uint8
	if s.elemsize <= gc.MaxSmallSize {
		class = ownclass(s.elemsize)
	}
	mp, c := owncache()
	if !ownuntake(s, i) {
		ownbadfree(p, s.elemsize, "ownfree: double free")
	}
	ownfreed(mp, c, s, i, p, class)
}

// ownfreed does the rest of ownfree for object i of s, which is at p and has just been
// marked as free. The class is 0 for an object that has its own span. mp and c are the
// results of owncache.
func ownfreed(mp *m, c *ownCache, s *mspan, i uintptr, p unsafe.Pointer, class uint8) {
	elemsize := s.elemsize
	if ownheap {
		ownclearkept(s, i)
	}
	if raceenabled {
		racefree(p, elemsize)
	}
	if msanenabled {
		msanfree(p, elemsize)
	}
	if asanenabled {
		asanpoison(p, elemsize)
	}

	if class == 0 {
		systemstack(func() {
			s.allocCount = 0
			ownLargeBytes.Add(-int64(elemsize))
			if ownheap {
				owncountlarge(elemsize, false)
			}
			ownfreespan(s)
		})
		releasem(mp)
		return
	}
	l := &c.list[class]
	x := gclinkptr(p)
	x.ptr().next = l.head
	l.head = x
	l.n++
	if ownheap {
		owncount(&c.counts, class, false)
	}
	if l.n > l.limit {
		systemstack(func() {
			if ownheap {
				ownflushcounts(&c.counts, class)
			}
			l.release(class, l.limit/2)
		})
	}
	releasem(mp)
}

// ownlookup returns the span and index of the object at p. It throws if
// there is no object of the given elemsize at p.
func ownlookup(p unsafe.Pointer, size, elemsize uintptr) (s *mspan, i uintptr) {
	s = spanOf(uintptr(p))
	// Only this allocator sets nelems in a manually-managed span.
	if s == nil || s.state.get() != mSpanManual || s.nelems == 0 || uintptr(p) < s.base() || uintptr(p) >= s.limit {
		ownbadfree(p, size, "ownfree: not an allocated object")
	}
	i = s.objIndex(uintptr(p))
	if s.base()+i*s.elemsize != uintptr(p) {
		ownbadfree(p, size, "ownfree: pointer to the interior of an object")
	}
	if s.elemsize != elemsize {
		ownbadfree(p, size, "ownfree: wrong size")
	}
	return s, i
}

// ownclaim marks the object that ownlookup found as free. It throws if the
// object was free already.
func (s *mspan) ownclaim(i uintptr, p unsafe.Pointer, size, elemsize uintptr) {
	if !ownuntake(s, i) {
		ownbadfree(p, size, "ownfree: double free")
	}
	// An object that was allocated until now kept its span in place.
	// Otherwise the span may have been freed and reused since the lookup.
	if spanOf(uintptr(p)) != s || s.state.get() != mSpanManual || s.elemsize != elemsize || s.base()+i*elemsize != uintptr(p) {
		ownbadfree(p, size, "ownfree: double free")
	}
}

// ownbadfree reports an invalid call of ownfree.
func ownbadfree(p unsafe.Pointer, size uintptr, msg string) {
	print("runtime: ownfree(", p, ", ", size, ")\n")
	throw(msg)
}

// owntrackalloc tells the race detector and the sanitizers about a new object.
func owntrackalloc(p unsafe.Pointer, size uintptr) {
	if raceenabled {
		racemalloc(p, size)
	}
	if msanenabled {
		msanmalloc(p, size)
	}
	if asanenabled {
		asanunpoison(p, size)
	}
}

// ownclass returns the size class for an object of 0 < size <= gc.MaxSmallSize.
func ownclass(size uintptr) uint8 {
	if size <= gc.SmallSizeMax-8 {
		return gc.SizeToSizeClass8[divRoundUp(size, gc.SmallSizeDiv)]
	}
	return gc.SizeToSizeClass128[divRoundUp(size-gc.SmallSizeMax, gc.LargeSizeDiv)]
}

// owninit prepares a new span for nelems objects of the given size.
// divMul is the size's entry in gc.SizeClassToDivMagic, or 0 if nelems is 1.
func (s *mspan) owninit(elemsize, nelems uintptr, divMul uint32) {
	s.elemsize = elemsize
	s.nelems = uint16(nelems)
	s.divMul = divMul
	s.limit = s.base() + nelems*elemsize
	s.allocCache = 0
}

// ownbit returns the location of the bit that is set while object i of s
// is allocated. It must be accessed atomically. If ownclaims is set, there are no
// such bits. See owntake.
//
// Spans for this allocator do not otherwise use allocCache, which has
// enough bits for every class of at least 128 bytes. For smaller classes,
// the bitmap is stored backwards from the end of the span.
func (s *mspan) ownbit(i uintptr) (word *uint64, bit uint64) {
	word = &s.allocCache
	if s.nelems > 64 {
		word = (*uint64)(unsafe.Pointer(s.base() + s.npages*pageSize - (i/64+1)*8))
	}
	return word, 1 << (i % 64)
}

// owntake marks object i of s, which the caller has taken from a free list, as
// allocated. It reports whether the object was free. If ownclaims is set, the word of
// the object says so. The caller is the only one who may use it, so this need not be
// atomic.
//
// This and the next two are not methods, since an importer can see what is inlined
// into the methods of an mspan.
func owntake(s *mspan, i uintptr) bool {
	if ownclaims {
		word := ownword(s, i)
		free := *word == ownFree
		*word = ownDead // until ownnewobject
		return free
	}
	word, bit := s.ownbit(i)
	return atomic.Or64(word, bit)&bit == 0
}

// ownuntake marks object i of s as free. It reports whether it was allocated. This is
// atomic so that it finds an object that two goroutines free. The span may be gone by
// then.
func ownuntake(s *mspan, i uintptr) bool {
	if ownclaims {
		return s.gcmarkBits != nil && atomic.Xchguintptr(ownword(s, i), ownFree) != ownFree
	}
	word, bit := s.ownbit(i)
	return atomic.And64(word, ^bit)&bit != 0
}

// ownistaken reports whether object i of s is allocated.
func ownistaken(s *mspan, i uintptr) bool {
	if ownclaims {
		return atomic.Loaduintptr(ownword(s, i)) != ownFree
	}
	word, bit := s.ownbit(i)
	return atomic.Load64(word)&bit != 0
}

// owncache disables preemption and returns the current M and the cache of
// its P. The caller must call releasem when it is done with the cache.
func owncache() (*m, *ownCache) {
	mp := acquirem()
	if pp := mp.p.ptr(); pp != nil && getg() != mp.gsignal {
		if t := ownCaches.table.Load(); t != nil && uint(pp.id) < uint(len(*t)) {
			if c := (*t)[pp.id]; c != nil {
				return mp, c
			}
		}
	}
	return mp, newowncache(mp)
}

// newowncache allocates the cache for the P of mp.
func newowncache(mp *m) *ownCache {
	if getg() == mp.gsignal {
		throw("ownalloc or ownfree during signal")
	}
	pp := mp.p.ptr()
	if pp == nil {
		throw("ownalloc or ownfree without a P")
	}

	c := (*ownCache)(persistentalloc(unsafe.Sizeof(ownCache{}), cpu.CacheLinePadSize, &memstats.other_sys))
	for class := 1; class < len(c.list); class++ {
		n := ownCacheBytes / uint32(gc.SizeClassToSize[class])
		c.list[class].limit = min(max(n, 1), ownCacheObjs)
	}

	systemstack(func() {
		lock(&ownCaches.lock)
		t := ownCaches.table.Load()
		if t == nil || int(pp.id) >= len(*t) {
			n := 8
			for n <= int(pp.id) {
				n *= 2
			}
			array := persistentalloc(uintptr(n)*goarch.PtrSize, goarch.PtrSize, &memstats.other_sys)
			bigger := (*[]*ownCache)(persistentalloc(unsafe.Sizeof([]*ownCache{}), goarch.PtrSize, &memstats.other_sys))
			*bigger = unsafe.Slice((**ownCache)(array), n)
			if t != nil {
				copy(*bigger, *t)
			}
			ownCaches.table.Store(bigger)
			t = bigger
		}
		(*t)[pp.id] = c
		unlock(&ownCaches.lock)
	})
	return c
}

// refill adds at least one object to the empty list l. The caller must
// own l and be non-preemptible.
//
//go:systemstack
func (l *ownList) refill(class uint8) {
	ct := &ownCentrals[class].ownCentral
	lockWithRankMayAcquire(&mheap_.lock, lockRankMheap)
	lock(&ct.lock)
	want := max(l.limit/2, 1)
	for l.n < want {
		s := ct.partial.first
		if s == nil {
			if l.n != 0 {
				// Don't allocate a span just to fill the batch.
				break
			}
			unlock(&ct.lock)
			s = ownallocspan(class)
			lock(&ct.lock)
			ct.partial.insert(s)
			ct.spans++
		}
		x := s.manualFreeList
		s.manualFreeList = x.ptr().next
		s.allocCount++
		if s.manualFreeList == 0 {
			ct.partial.remove(s)
		}
		x.ptr().next = l.head
		l.head = x
		l.n++
		ct.out++
	}
	unlock(&ct.lock)
}

// release moves objects from l to the central list until keep are left.
// The caller must own l and be non-preemptible.
//
//go:systemstack
func (l *ownList) release(class uint8, keep uint32) {
	if l.n <= keep {
		return
	}
	ct := &ownCentrals[class].ownCentral
	var empty *mspan // linked through next
	lockWithRankMayAcquire(&mheap_.lock, lockRankMheap)
	lock(&ct.lock)
	for l.n > keep {
		x := l.head
		l.head = x.ptr().next
		l.n--
		ct.out--
		s := spanOfUnchecked(uintptr(x))
		if s.manualFreeList == 0 {
			ct.partial.insert(s)
		}
		x.ptr().next = s.manualFreeList
		s.manualFreeList = x
		s.allocCount--
		if s.allocCount == 0 {
			ct.partial.remove(s)
			ct.spans--
			s.next = empty
			empty = s
		}
	}
	unlock(&ct.lock)
	for empty != nil {
		s := empty
		empty = s.next
		s.next = nil
		ownfreespan(s)
	}
}

// ownallocspan returns a new span of the given class. All its objects are
// on manualFreeList.
//
//go:systemstack
func ownallocspan(class uint8) *mspan {
	s := mheap_.allocManual(uintptr(gc.SizeClassToNPages[class]), ownSpanType)
	if s == nil {
		throw("out of memory")
	}
	size := uintptr(gc.SizeClassToSize[class])
	nbytes := s.npages * pageSize
	n := nbytes / size
	if ownclaims {
		n = ownspanobjects(size, nbytes)
	}
	if !ownclaims && n > 64 {
		// Reserve space for the bitmap. See ownbit.
		bitmap := divRoundUp(n, 64) * 8
		n = min(n, (nbytes-bitmap)/size)
		memclrNoHeapPointers(unsafe.Pointer(s.base()+nbytes-bitmap), bitmap)
	}
	s.owninit(size, n, gc.SizeClassToDivMagic[class])
	if ownheap {
		s.userArenaChunkFree = addrRange{} // See ownmark.
		owncountspan(int64(nbytes))
	}
	if ownclaims {
		owninitclaims(s)
	}
	for i := n; i > 0; i-- {
		x := gclinkptr(s.base() + (i-1)*size)
		x.ptr().next = s.manualFreeList
		s.manualFreeList = x
	}
	return s
}

// ownfreespan returns a span without allocated objects to the page heap.
//
//go:systemstack
func ownfreespan(s *mspan) {
	if gcphase != _GCoff {
		throw("ownfree: garbage collector is running")
	}
	s.manualFreeList = 0
	if ownheap {
		owncountspan(-int64(s.npages * pageSize))
	}
	if ownclaims {
		ownfreeclaims(s)
	}
	mheap_.freeManual(s, ownSpanType)
}

// ownflush empties the caches of all Ps, which returns every span without
// an allocated object to the page heap. It does not stop the world, and
// other goroutines may refill their caches before it returns.
//
// It must be called on a user stack without holding any locks, and may
// block.
func ownflush() {
	// This keeps the set of Ps from changing.
	semacquire(&worldsema)
	forEachP(waitReasonFlushProcCaches, func(pp *p) {
		ownflushcache(pp.id)
	})
	// Nothing else can access the caches of Ps that no longer exist.
	systemstack(func() {
		if t := ownCaches.table.Load(); t != nil {
			for id := gomaxprocs; int(id) < len(*t); id++ {
				ownflushcache(id)
			}
		}
	})
	// As in startTheWorld, hand off directly to the next waiter. A loop of
	// flushes would otherwise keep others from stopping the world.
	mp := acquirem()
	semrelease1(&worldsema, true, 0)
	releasem(mp)
}

// ownflushcache empties the cache of the P with the given ID. The P must
// be at a safe point.
//
//go:systemstack
func ownflushcache(id int32) {
	t := ownCaches.table.Load()
	if t == nil || int(id) >= len(*t) || (*t)[id] == nil {
		return
	}
	c := (*t)[id]
	// The records of a span are smaller than its objects. See owninitclaims.
	for class := len(c.list) - 1; class >= 0; class-- {
		if ownheap {
			ownflushcounts(&c.counts, uint8(class))
		}
		c.list[class].release(uint8(class), 0)
	}
}

// ownStats describes the memory held by the allocator. Memory in mapped
// that is neither allocated nor cached is the free part of spans that contain
// an allocated or cached object.
type ownStats struct {
	// Bytes in allocated objects, including rounding. This leaves out what
	// the runtime has allocated for itself (see newrecord).
	live uint64

	// By size class. Class 0 is for objects that have their own span.
	cached [gc.NumSizeClasses]uint64 // bytes in objects cached by Ps
	mapped [gc.NumSizeClasses]uint64 // bytes in spans obtained from the page heap
}

// readownstats returns statistics as of the call. It stops the world, and
// must be called on a user stack without holding any locks.
func readownstats() ownStats {
	var stats ownStats
	stw := stopTheWorld(stwReadMemStats)
	systemstack(func() {
		// No P is inside the allocator, because it is not preemptible.
		if t := ownCaches.table.Load(); t != nil {
			for _, c := range *t {
				if c == nil {
					continue
				}
				for class := range c.list {
					stats.cached[class] += uint64(c.list[class].n) * uint64(gc.SizeClassToSize[class])
				}
			}
		}
		for class := range ownCentrals {
			ct := &ownCentrals[class].ownCentral
			stats.live += ct.out*uint64(gc.SizeClassToSize[class]) - stats.cached[class]
			stats.mapped[class] = ct.spans * uint64(gc.SizeClassToNPages[class]) * pageSize
		}
		large := ownLargeBytes.Load()
		stats.live += large
		stats.mapped[0] = large
		stats.live -= ownRecordBytes.Load()
	})
	startTheWorld(stw)
	return stats
}
