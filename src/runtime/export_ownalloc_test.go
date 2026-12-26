// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/gc"
	"unsafe"
)

var (
	Ownalloc = ownalloc
	Ownfree  = ownfree
	Ownflush = ownflush
)

// OwnfreeLate looks up the object at p, calls f, and then marks the object
// as free. This is what ownfree does if it is delayed between the two steps.
func OwnfreeLate(p unsafe.Pointer, size uintptr, f func()) {
	elemsize := OwnRoundedSize(size)
	s, i := ownlookup(p, size, elemsize)
	f()
	s.ownclaim(i, p, size, elemsize)
}

type OwnStats struct {
	Live, Cached, Mapped uint64
}

func ReadOwnStats() OwnStats {
	s := readownstats()
	return OwnStats{s.live, s.cached, s.mapped}
}

// OwnCacheLimit returns the most objects of the given size that a P may
// cache, and the most bytes it may cache for all classes together.
func OwnCacheLimit(size uintptr) (objs, total uintptr) {
	mp, c := owncache()
	for class := range c.list {
		total += uintptr(c.list[class].limit) * uintptr(gc.SizeClassToSize[class])
	}
	if size <= gc.MaxSmallSize {
		objs = uintptr(c.list[ownclass(size)].limit)
	}
	releasem(mp)
	return objs, total
}

// OwnSpanSize returns the size of the spans that hold objects of the given
// size.
func OwnSpanSize(size uintptr) uintptr {
	if size > gc.MaxSmallSize {
		return alignUp(size, pageSize)
	}
	return uintptr(gc.SizeClassToNPages[ownclass(size)]) * pageSize
}

func OwnSizeClasses() []uint16 { return gc.SizeClassToSize[1:] }

func OwnRoundedSize(size uintptr) uintptr { return roundupsize(size, true) }

func OwnZeroBase() unsafe.Pointer { return unsafe.Pointer(&zerobase) }

func OwnPid() int32 {
	mp := acquirem()
	id := mp.p.ptr().id
	releasem(mp)
	return id
}

// OwnallocSystemStack allocates and frees on the system stack while
// holding a lock that may be held when acquiring the heap lock.
func OwnallocSystemStack(size uintptr) {
	systemstack(func() {
		lock(&sched.lock)
		p := ownalloc(size)
		ownfree(p, size)
		unlock(&sched.lock)
	})
}

// OwnallocBadContext calls ownalloc without a P or, seemingly, on the
// signal stack. It does not return.
func OwnallocBadContext(signal bool) {
	systemstack(func() {
		mp := getg().m
		if signal {
			mp.gsignal = getg()
		} else {
			mp.p = 0
		}
		ownalloc(8)
	})
}

// OwnStackSpan returns the address of a span that belongs to the stack
// allocator.
func OwnStackSpan() unsafe.Pointer {
	return unsafe.Pointer(spanOf(getg().stack.lo).base())
}
