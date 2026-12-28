// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && !goownership.claims

// The release of an object that has one owner. See ownheap.go. If the runtime
// counts claims, ownclaims.go has this instead.

package runtime

import (
	"internal/abi"
	"internal/runtime/atomic"
	"internal/runtime/maps"
	"internal/runtime/sys"
	"unsafe"
)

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
