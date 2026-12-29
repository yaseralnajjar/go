// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && goownership.claims

// Counts of the claims on each object.
//
// If ownclaims is set, an object from mallocgc can have several owners. Each has
// a claim, and the object is freed when the last claim has been given up. These
// have claims:
//
//   - a slot, which is a pointer word in the heap, in a global, or in a variable
//     that is in the memory of a frame. A slot that refers to its own object has
//     none, since the object would then never be freed.
//   - a value for which the compiler has taken one with ownretain,
//   - the result of a function, on its way to the caller,
//   - the runtime, for what it keeps: the function of a go or defer statement,
//     the value of a panic, the argument of a timer, and so on.
//
// Arguments are loans. The caller makes sure that what they refer to exists
// until the call returns.
//
// Compiled code calls the functions under "Interface to compiled code" where an
// ordinary program has write barriers, and at the ends of the values for which it
// has taken claims. The functions of the runtime that write to slots do their
// part in bulkBarrierPreWrite and its relatives.
//
// # Counts
//
// Beside the objects, a span has a word for each of them (see ownfind), and a
// record of where the object has pointers (see ownpointers). The word is
//
//   - ownClaim times the number of claims beyond the first, so 0 for a new object,
//   - a number with the lowest two bits set if the object is never freed (see
//     ownkeepall). Adding and subtracting claims does not change these bits.
//   - or an address in another dead object, or 0, with only the lowest bit set, if
//     the object is dead,
//   - or ownFree if it is not allocated. This also has only the lowest bit of the
//     two set.
//
// If the object has a weak pointer, it is watched, and ownWatched is added to the
// first of these.
//
// Whoever finds that there are no further claims has the only one. It need not
// use an atomic operation to give that up, since nobody else can do anything
// with the object, not even take a claim. That is not so for a watched object. But
// its word is never 0, so that all claims are given up by atomic operations.
//
// # Drops
//
// When the last claim on an object is given up, the object is dead. Its slots
// give up their claims, and then it is freed. This may go on for a long time, may
// need locks, and must not happen between a call of ownstore or ownmove and the
// store that follows. The object that contains the slot may be reachable only
// through the old value, as in
//
//	n.parent.child = nil
//
// So a dead object first goes to a list that belongs to the goroutine. The list
// is linked through the words of the dead objects, so it needs no memory. The
// next call of a function that gives up a claim frees what it finds there, if it
// may (see owndrain). So do operations that can block, and the end of the
// goroutine. There is no recursion, since what dies meanwhile goes to the same
// list, and the goroutine can be preempted after every few objects.
//
// ownrelease(nil) does nothing but that.
//
// # Pointer atomics
//
// A load by ownloadptr takes a claim on what it has found. The slot may refer to
// something else by then, and must not have given up its claim. So each P says from
// which slot it is loading, and whoever replaces a pointer atomically looks at that
// first. If somebody is loading from the same slot, the old pointer goes to a list, and
// the claim is given up when each P has been at a safe point after that. See ownloading
// and ownretireclaim.
//
// A slot that is not an atomic.Pointer always takes the second way. Package sync, and
// copies of its Pool, read such a slot by an ordinary load. They cannot be preempted
// before they are done with the pointer, so they are not at a safe point.
//
// # Weak pointers
//
// A weak.Pointer refers to a handle, which has the address of the object, or 0 when
// that is dead. The handle is an object too. Each weak.Pointer has a claim on it, and
// so has the special record that leads from the object to the handle. Neither has one
// on the object itself.
//
// Making a strong pointer takes a claim that nobody can vouch for. These rules make
// that safe (see ownstrong):
//
//   - The last claim on a watched object ends by an atomic operation, after which the
//     word does not say any more that the object is alive. A new claim is taken by a
//     compare-and-swap operation on a word that says so. Hence one of the two comes
//     first, and the other one takes notice.
//   - The handle becomes 0 before the object is free, and before its finalizer can
//     run. This happens under the speciallock of the span. Whoever holds that and
//     finds an address in the handle can use the word of the object, since the memory
//     is not in use for anything else yet.
//
// An object that a finalizer brings back is not watched. If it gets another weak
// pointer, that has a new handle.
//
// # What keeps an object longer
//
//   - Cycles are never freed.
//   - memclrHasPointers does not know where a variable in a frame has pointers.
//     Their claims are lost. ownclaimstats counts such calls.
//
// In contrast to a runtime without claims, finalizers and cleanups run. See
// ownendspecials.

package runtime

import (
	"internal/abi"
	"internal/goarch"
	"internal/goexperiment"
	"internal/goos"
	"internal/runtime/atomic"
	"internal/runtime/sys"
	"unsafe"
)

// ownclaims reports whether the runtime counts the claims on objects.
const ownclaims = true

const (
	// See Counts at the top of this file.
	ownDead      = 1 // in the lowest two bits if the object is dead or not allocated
	ownPermanent = 3 // the same if it is never freed
	ownClaim     = 4 // one claim

	// ownFree is the word of an object that is not allocated. No object is at an
	// address of ownFree &^ ownDead, so it is different from that of a dead one.
	ownFree = 4 | ownDead

	// ownWatched is added to the word of an object that has a weak pointer. The
	// word is then negative, for which the functions that change it look anyway.
	// The top three bits are ownWatchedTop as long as the object is alive. Without
	// any claims, the word is ownWatched - ownClaim, and they are different.
	ownWatched      = ownWatchedTop << ownWatchedShift
	ownWatchedTop   = 6
	ownWatchedShift = 8*goarch.PtrSize - 3

	// ownStrongTries is the number of times that ownstrong tries to change a word
	// before it lets go of the lock.
	ownStrongTries = 16

	// ownDropBatch is the number of objects and slots after which the goroutine
	// can be preempted.
	ownDropBatch = 2048
)

// ownClaimStats counts what leaves claims behind.
var ownClaimStats struct {
	untyped atomic.Int64 // calls of memclrHasPointers for a frame
	watched atomic.Int64 // objects with a weak pointer
}

// An ownG is what a goroutine knows about claims.
type ownG struct {
	closure *funcval // the function of the go statement, a claim
	drop    uintptr  // aligned address in the first of the dead objects, linked through their words

	// returns has the calls of deferreturn whose deferred function is running and has
	// a claim, the last one first. They are not in the list of panics.
	returns *_panic

	downs   ownDowns   // see ownsettlelater
	orphans ownOrphans // see ownCell.orphaned
}

// An ownP is what other Ps have to know about a P.
type ownP struct {
	loading uintptr // atomic; address of the slot from which ownloadptr loads, or 0
	storing uintptr // atomic; address of the slot that ownplainstore changes, or 0
}

// ownLoadSpins is how often ownloading looks at a P that loads from the slot.
const ownLoadSpins = 64

// Interface to compiled code. For ownretain and ownrelease, see ownclaims_*.go.

// ownstore must be called before p is stored in slot, which must be initialized.
// It takes a claim on p and gives up the one on the old value. The object that
// this leaves without a claim, if any, is not freed before the store.
//
//go:linkname ownstore
//go:nosplit
func ownstore(slot *unsafe.Pointer, p unsafe.Pointer) {
	owndrain()
	old := *slot
	if old == p {
		return
	}
	w, wold := ownfind(uintptr(p)), ownfind(uintptr(old))
	if w == nil && wold == nil {
		return
	}
	self := ownfind(uintptr(unsafe.Pointer(slot)))
	if ownismember(self) {
		if ownplainslot(self, slot, w, wold) {
			if w != nil {
				ownadd(w, uintptr(p))
			}
			if ownplainstore(slot, p, w) || ownmemberstore(self, (*uintptr)(unsafe.Pointer(slot)), uintptr(p), true) {
				return
			}
			old = *slot
			if wold = ownfind(uintptr(old)); wold != nil && wold != self {
				ownsub(wold, uintptr(old))
			}
			return
		}
		if ownmemberstore(self, (*uintptr)(unsafe.Pointer(slot)), uintptr(p), false) {
			return
		}
	}
	if w != nil && w != self {
		ownadd(w, uintptr(p))
	}
	if wold != nil && wold != self {
		ownsub(wold, uintptr(old))
	}
}

// ownput is ownstore for a p on which the caller has a claim that it does not need
// any more. The slot gets this claim.
//
//go:linkname ownput
//go:nosplit
func ownput(slot *unsafe.Pointer, p unsafe.Pointer) {
	owndrain()
	self := ownfind(uintptr(unsafe.Pointer(slot)))
	if ownismember(self) {
		w := ownfind(uintptr(p))
		if ownplainslot(self, slot, w, ownfind(uintptr(*slot))) && ownplainstore(slot, p, w) {
			return
		}
		if ownmemberstore(self, (*uintptr)(unsafe.Pointer(slot)), uintptr(p), true) {
			return
		}
	}
	if self != nil && self == ownfind(uintptr(p)) {
		ownsub(self, uintptr(p))
	}
	old := *slot
	if w := ownfind(uintptr(old)); w != nil && w != self {
		ownsub(w, uintptr(old))
	}
}

// ownmove must be called before a value of the given type is copied from src to
// dst, which must be initialized. If src is nil, dst is going to be cleared. Like
// ownstore, it frees nothing that the copy may still need.
//
//go:linkname ownmove
//go:nosplit
func ownmove(typ *_type, dst, src unsafe.Pointer) {
	owndrain()
	if dst != src && typ.Pointers() {
		ownbulk(uintptr(dst), uintptr(src), typ.PtrBytes, typ)
	}
}

// ownclaimframe takes the claims of the variable at p, which is in a frame. The
// function calls it for a parameter, whose words are loans until then.
//
//go:linkname ownclaimframe
//go:nosplit
func ownclaimframe(typ *_type, p unsafe.Pointer) {
	if typ.Pointers() {
		ownclaimslots(ownvalues(typ, uintptr(p)), 0, uintptr(p)+typ.PtrBytes, 0, 0)
	}
}

// owndropframe gives up the claims of the variable at p, which is in a frame and
// is not used any more. It does not write to it.
//
//go:linkname owndropframe
//go:nosplit
func owndropframe(typ *_type, p unsafe.Pointer) {
	if typ.Pointers() {
		slots := ownvalues(typ, uintptr(p))
		for {
			var addr uintptr
			if slots, addr = slots.next(uintptr(p) + typ.PtrBytes); addr == 0 {
				break
			}
			// Many variables are not used on every way through a function.
			if old := *(*uintptr)(unsafe.Pointer(addr)); old != 0 {
				owngiveup(old, 0, 0)
			}
		}
	}
	owndrain()
}

// ownclear clears the n bytes at p, which consist of values of the given type. It
// is memclrHasPointers for a caller that knows the type.
//
//go:linkname ownclear
//go:nosplit
func ownclear(typ *_type, p unsafe.Pointer, n uintptr) {
	if n != 0 && typ.Pointers() {
		ownbulk(uintptr(p), 0, n, typ)
	}
	memclrNoHeapPointers(p, n)
	owndrain()
}

// ownloadptr atomically loads *slot and returns it with a claim.
//
// Whoever replaces the pointer gives up the claim of the slot only when they know that
// this P does not load from it, see ownloading, or that it has been at a safe point, and
// there is none in this function.
//
//go:linkname ownloadptr
//go:nosplit
func ownloadptr(slot *unsafe.Pointer) unsafe.Pointer {
	own := &getg().m.p.ptr().own
	atomic.Xchguintptr(&own.loading, uintptr(unsafe.Pointer(slot)))
	p := atomic.Loadp(unsafe.Pointer(slot))
	ownretain(p)
	own.loaded()
	return p
}

// Counts.

// An ownPage says where the words of the objects in a page of the heap are, so that
// nothing has to be read from the span. It is 0 for a page that never had objects
// from ownalloc.
type ownPage struct {
	// words is the address of the word of the first object in the span, less
	// ownPageOffset and shifted by ownPageObjectBits, and the number of objects.
	words  uint64
	divMul uint32 // as in mspan
	base   uint32 // the lower part of the address of the span
}

const (
	ownPageObjectBits = 64 - 48

	// ownPageOffset makes the addresses fit in the other bits. See
	// arenaBaseOffset, which is something else on amd64.
	ownPageOffset = 0x0a00000000000000 * goos.IsAix

	// These are the values of words for a page whose objects have been freed: one
	// that is free, and one that something else uses now.
	ownPageFree  = 1 << ownPageObjectBits
	ownPageOther = 2 << ownPageObjectBits

	// ownPages covers so many arenas: 1 TiB, or all of a smaller address space.
	ownPagesArenas = 1 << (32 + 8*_64bit) / heapArenaBytes
)

// An ownPageTable has the pages of the arenas from the address base on.
type ownPageTable struct {
	base   uintptr
	arenas [ownPagesArenas]*[pagesPerArena]ownPage
	lock   mutex       // to add to arenas, and to set base before the first one
	beyond atomic.Bool // there are objects that arenas does not cover
}

var ownPages ownPageTable

// ownfind returns the location of the word of the object that p points into. It
// returns nil if p does not point into an object from ownalloc.
//
//go:nosplit
func ownfind(p uintptr) *uintptr {
	a := (p - ownPages.base) / heapArenaBytes
	if a >= uintptr(len(ownPages.arenas)) {
		if p != 0 && ownPages.beyond.Load() {
			return ownfindslow(p)
		}
		return nil
	}
	pages := ownPages.arenas[a]
	if pages == nil {
		return nil
	}
	x := &pages[p/pageSize%pagesPerArena]
	// See mspan.objIndex. The difference is wrong only in a large object, for
	// which divMul is 0.
	i := uint64(uint32(p)-x.base) * uint64(x.divMul) >> 32
	if i >= x.words%(1<<ownPageObjectBits) {
		if x.words == ownPageFree {
			return ownfindslow(p)
		}
		return nil
	}
	return (*uintptr)(unsafe.Pointer(uintptr(x.words>>ownPageObjectBits + ownPageOffset + i*goarch.PtrSize)))
}

// ownfindslow is ownfind for any p. It reports a pointer to memory that is free.
//
//go:nosplit
//go:noinline
func ownfindslow(p uintptr) *uintptr {
	s := spanOf(p)
	if s == nil || p < s.base() || p >= s.limit {
		return nil
	}
	if !isown(s) {
		if s.state.get() == mSpanDead {
			ownbadclaim(p, "ownrelease: not an allocated object")
		}
		return nil
	}
	return ownword(s, s.objIndex(p))
}

// ownsetpages sets the entries for the pages of s to x.
//
//go:systemstack
func ownsetpages(s *mspan, x ownPage) {
	for i := range s.npages {
		p := s.base() + i*pageSize
		pages := ownarenapages(p)
		if pages == nil {
			ownPages.beyond.Store(true)
			continue
		}
		pages[p/pageSize%pagesPerArena] = x
	}
}

// ownusepages is called when pages from p on get a use, and when they are free again.
// Pointers to pages in use may be frequent, as to a stack, so ownfind should not
// need ownfindslow for them.
func ownusepages(p, npages uintptr, used bool) {
	old, new := uint64(ownPageFree), uint64(ownPageOther)
	if !used {
		old, new = new, old
	}
	for end := p + npages*pageSize; p < end; p += pageSize {
		a := (p - ownPages.base) / heapArenaBytes
		if a >= uintptr(len(ownPages.arenas)) {
			continue
		}
		pages := (*[pagesPerArena]ownPage)(atomic.Loadp(unsafe.Pointer(&ownPages.arenas[a])))
		if pages == nil {
			continue
		}
		if x := &pages[p/pageSize%pagesPerArena]; x.words == old {
			x.words = new
		}
	}
}

// ownarenapages returns the entries for the arena that contains p, or nil if
// ownPages does not cover it.
//
//go:systemstack
func ownarenapages(p uintptr) *[pagesPerArena]ownPage {
	lock(&ownPages.lock)
	if ownPages.base == 0 && _64bit != 0 {
		// Most heaps grow up from here, but not all spans are above the first
		// one: the heap starts anywhere in its first arena, and that can have
		// room for a small span when it had none for this one.
		first := alignDown(p, heapArenaBytes)
		ownPages.base = first - min(first-heapArenaBytes, ownPagesArenas/2*heapArenaBytes)
	}
	var pages *[pagesPerArena]ownPage
	if a := (p - ownPages.base) / heapArenaBytes; a < uintptr(len(ownPages.arenas)) {
		pages = ownPages.arenas[a]
		if pages == nil {
			pages = (*[pagesPerArena]ownPage)(persistentalloc(unsafe.Sizeof(*pages), goarch.PtrSize, &memstats.gcMiscSys))
			atomic.StorepNoWB(unsafe.Pointer(&ownPages.arenas[a]), unsafe.Pointer(pages))
		}
	}
	unlock(&ownPages.lock)
	return pages
}

// ownword returns the location of the word of object i of s.
//
//go:nosplit
func ownword(s *mspan, i uintptr) *uintptr {
	return (*uintptr)(add(unsafe.Pointer(s.gcmarkBits), i*goarch.PtrSize))
}

// ownadd adds a claim to an object with the given word.
//
//go:nosplit
func ownadd(word *uintptr, p uintptr) {
	if n, ok := owntryadd(word); !ok {
		ownaddslow(p, word, n)
	}
}

// owntryadd is ownadd without ownaddslow. If that is needed, ok is false, and n is
// its argument.
//
//go:nosplit
func owntryadd(word *uintptr) (n uintptr, ok bool) {
	n = atomic.Loaduintptr(word)
	if n&ownDead != 0 {
		return n, false
	}
	n = atomic.Xadduintptr(word, ownClaim)
	return n, n&ownPermanent == 0 && int(n) > 0
}

// ownaddslow does the rest of ownadd if the word was n without a change, because
// the object is not alive, or has become n.
//
//go:nosplit
func ownaddslow(p uintptr, word *uintptr, n uintptr) {
	switch n & ownPermanent {
	case ownPermanent:
	case ownMember:
		// See ownsettlelater.
		if n&ownMemberMask == ownMemberOne && !owncellof(n).counted.Load() {
			ownsettle(p, word, true)
		}
	case 0:
		if !ownwatched(n) {
			ownbadclaim(p, "ownretain: too many claims")
		}
	default:
		ownbadclaim(p, "ownretain: object is dead")
	}
}

// ownwatched reports whether the word n is that of a watched object with claims, which
// is not permanent.
//
//go:nosplit
func ownwatched(n uintptr) bool {
	return n>>ownWatchedShift == ownWatchedTop && n&ownPermanent == 0
}

// ownsub gives up a claim on the object that p points into, which has the given
// word. If it was the last one, the object goes to the list of the goroutine.
//
//go:nosplit
func ownsub(word *uintptr, p uintptr) {
	if n, ok := owntrysub(word); !ok {
		ownsubslow(word, p, n)
	}
}

// owntrysub is to ownsub as owntryadd is to ownadd.
//
//go:nosplit
func owntrysub(word *uintptr) (n uintptr, ok bool) {
	n = atomic.Loaduintptr(word)
	if n == 0 || n&ownDead != 0 {
		return n, false
	}
	n = atomic.Xadduintptr(word, ^uintptr(ownClaim-1)) // -ownClaim
	return n, n&ownPermanent == 0 && int(n) >= 0
}

// ownsubslow does the rest of ownsub if the word was n without a change, because
// the object is not alive or has a single claim, or has become n.
//
//go:nosplit
func ownsubslow(word *uintptr, p, n uintptr) {
	if n&ownPermanent == ownPermanent || ownwatched(n) {
		return
	}
	if n&ownPermanent == ownMember {
		if n&ownMemberMask == ownMemberNone {
			ownsettlelater(word, owncellof(n))
		}
		return
	}
	// Others may have given up their claims between the load and the change.
	if n != 0 && n != ^uintptr(ownClaim-1) && n != ownWatched-ownClaim {
		ownbadclaim(p, "ownrelease: object is dead")
	}

	gp := getg()
	if gp == gp.m.gsignal {
		ownbadclaim(p, "ownrelease: on the signal stack")
	}
	if curg := gp.m.curg; curg != nil {
		gp = curg
	}
	// Nobody else has a claim, so nobody else may change the word. ownstrong only
	// loads it unless the object is alive.
	*word = gp.own.drop | ownDead
	gp.own.drop = alignDown(p, 8)
}

// ownbadclaim reports an invalid use of a claim on p.
//
//go:nosplit
//go:noinline
func ownbadclaim(p uintptr, msg string) {
	systemstack(func() {
		ownbadrelease(unsafe.Pointer(p), msg)
	})
}

// ownclaimcount returns the number of claims on the object that p points into: 0
// if it is dead, and -1 if it is permanent or not an object. Tests use it.
//
//go:linkname ownclaimcount
func ownclaimcount(p unsafe.Pointer) int {
	word := ownfind(uintptr(p))
	if word == nil {
		return -1
	}
	switch n := atomic.Loaduintptr(word); n & ownPermanent {
	case ownPermanent:
		return -1
	case ownDead:
		return 0
	case ownMember:
		return ownmembercount(word)
	default:
		if n == ownWatched-ownClaim {
			return 0 // about to be dead
		}
		if ownwatched(n) {
			n -= ownWatched
		}
		return int(n/ownClaim) + 1
	}
}

// ownclaimstats returns the number of times that memclrHasPointers has left
// claims behind, and the number of objects that have a weak pointer.
//
//go:linkname ownclaimstats
func ownclaimstats() (untyped, watched int64) {
	return ownClaimStats.untyped.Load(), ownClaimStats.watched.Load()
}

// Layout of spans.
//
// If heapBitsInSpan is true for the size of the objects, the span ends with
//
//	a word for each object
//	a mask of pointers for each object, of ownmasksize bytes
//
// Objects of a size that is a power of two are still aligned, since they start at
// the beginning of the span.
//
// For larger objects this would take up too much of the span, up to half of it.
// There, a record has
//
//	a word for each object
//	a pointer to the type for each object, or nil if it has no pointers
//	the number of bytes that a drop has done, for an object with its own span
//
// Manually-managed spans do not use gcmarkBits otherwise. It is the address of the
// words.

// ownmasksize returns the size of the mask for an object of a size for which
// heapBitsInSpan is true. No two objects share a byte, since they can be allocated
// at the same time by different Ps.
//
//go:nosplit
func ownmasksize(elemsize uintptr) uintptr {
	switch words := elemsize / goarch.PtrSize; {
	case words <= 8:
		return 1
	case words <= 16:
		return 2
	case words <= 32:
		return 4
	default:
		return 8
	}
}

// ownclaimsize returns the size of what a span has at its end for n objects.
func ownclaimsize(elemsize, n uintptr) uintptr {
	return n*goarch.PtrSize + alignUp(n*ownmasksize(elemsize), 8)
}

// ownspanobjects returns the number of objects of the given size in a span of
// nbytes, including what belongs to them.
func ownspanobjects(elemsize, nbytes uintptr) uintptr {
	n := nbytes / elemsize
	if !heapBitsInSpan(elemsize) {
		return n
	}
	for {
		size := n*elemsize + ownclaimsize(elemsize, n)
		if size <= nbytes {
			return n
		}
		n -= max((size-nbytes)/(2*elemsize), 1)
	}
}

// ownrecordsize returns the size of the record for a span with n objects for which
// heapBitsInSpan is false.
func ownrecordsize(n uintptr) uintptr { return (2*n + 1) * goarch.PtrSize }

// owninitclaims prepares s, whose objects are all free.
//
//go:systemstack
func owninitclaims(s *mspan) {
	n := uintptr(s.nelems)
	var words unsafe.Pointer
	if heapBitsInSpan(s.elemsize) {
		words = unsafe.Pointer(s.base() + s.npages*pageSize - ownclaimsize(s.elemsize, n))
	} else {
		words = newrecord(ownrecordsize(n))
	}
	s.gcmarkBits = (*gcBits)(words)
	for i := range n {
		*ownword(s, i) = ownFree
	}
	ownsetpages(s, ownPage{
		words:  (uint64(uintptr(words))-ownPageOffset)<<ownPageObjectBits | uint64(n),
		divMul: s.divMul,
		base:   uint32(s.base()),
	})
}

// ownfreeclaims frees the record of s, if it has one.
//
//go:systemstack
func ownfreeclaims(s *mspan) {
	ownsetpages(s, ownPage{words: ownPageFree})
	if !heapBitsInSpan(s.elemsize) {
		freerecord(unsafe.Pointer(s.gcmarkBits), ownrecordsize(uintptr(s.nelems)))
	}
	s.gcmarkBits = nil
}

// owntypeslot returns where s has the type of object i, for which heapBitsInSpan
// is false.
//
//go:nosplit
func (s *mspan) owntypeslot(i uintptr) **_type {
	return (**_type)(unsafe.Pointer(ownword(s, uintptr(s.nelems)+i)))
}

// owndropped returns where s, which has a single object, has the number of bytes
// that a drop has done.
func (s *mspan) owndropped() *uintptr { return ownword(s, 2) }

// ownnewobject gives the new object at p one claim, and records its pointers. It
// has room for size bytes with values of type typ, which may be nil if there are
// none.
func ownnewobject(p unsafe.Pointer, size uintptr, typ *_type) {
	s := spanOfUnchecked(uintptr(p))
	i := s.objIndex(uintptr(p))
	if typ != nil && !typ.Pointers() {
		typ = nil
	}
	if heapBitsInSpan(s.elemsize) {
		s.ownsetmask(i, ownmask(size, typ))
	} else {
		*s.owntypeslot(i) = typ
		if s.nelems == 1 {
			*s.owndropped() = 0
		}
	}
	*ownword(s, i) = 0
	// As in ownalloc.
	publicationBarrier()
}

// ownmask returns the mask of the pointers in size bytes with values of type typ.
// See writeHeapBitsSmall.
func ownmask(size uintptr, typ *_type) uintptr {
	if typ == nil {
		return 0
	}
	elem := readUintptr(getGCMask(typ))
	if typ.Size_ == goarch.PtrSize {
		return 1<<(size/goarch.PtrSize) - 1
	}
	mask := elem
	for off := typ.Size_; off < size; off += typ.Size_ {
		mask |= elem << (off / goarch.PtrSize)
	}
	return mask
}

// ownmaskslot returns the location of the mask of object i of s.
//
//go:nosplit
func (s *mspan) ownmaskslot(i uintptr) unsafe.Pointer {
	return add(unsafe.Pointer(ownword(s, uintptr(s.nelems))), i*ownmasksize(s.elemsize))
}

func (s *mspan) ownsetmask(i, mask uintptr) {
	switch p := s.ownmaskslot(i); ownmasksize(s.elemsize) {
	case 1:
		*(*uint8)(p) = uint8(mask)
	case 2:
		*(*uint16)(p) = uint16(mask)
	case 4:
		*(*uint32)(p) = uint32(mask)
	default:
		*(*uint64)(p) = uint64(mask)
	}
}

// ownpointers returns an iterator over the pointer words of object i of s.
//
//go:nosplit
func ownpointers(s *mspan, i uintptr) typePointers {
	base := s.base() + i*s.elemsize
	if !heapBitsInSpan(s.elemsize) {
		if typ := *s.owntypeslot(i); typ != nil {
			return ownvalues(typ, base)
		}
		return typePointers{}
	}
	var mask uintptr
	switch p := s.ownmaskslot(i); ownmasksize(s.elemsize) {
	case 1:
		mask = uintptr(*(*uint8)(p))
	case 2:
		mask = uintptr(*(*uint16)(p))
	case 4:
		mask = uintptr(*(*uint32)(p))
	default:
		mask = uintptr(*(*uint64)(p))
	}
	return typePointers{elem: base, addr: base, mask: mask}
}

// ownvalues returns an iterator over the pointer words of the values of type typ
// at p, which can be in any memory. The caller limits it.
//
//go:nosplit
func ownvalues(typ *_type, p uintptr) typePointers {
	return typePointers{elem: p, addr: p, mask: readUintptr(getGCMask(typ)), typ: typ}
}

// Slots.

// ownbulk does what ownstore does for each slot in the size bytes at dst, before
// they are overwritten from src, or cleared if src is 0. The caller must use
// owndrain only afterwards.
//
// typ is the type of the values, or nil if it is not known. See
// bulkBarrierPreWrite.
//
//go:nosplit
func ownbulk(dst, src, size uintptr, typ *_type) {
	var s *mspan
	var lo, hi uintptr // the object that contains dst
	if self := ownfind(dst); self != nil {
		if ownismember(self) && ownmemberbulk(self, dst, src, size, typ, false) {
			return
		}
		s = spanOfUnchecked(dst)
		lo = s.objBase(dst)
		hi = lo + s.elemsize
	} else if typ == nil {
		s = spanOf(dst)
	}

	var slots typePointers
	switch {
	case typ != nil:
		slots = ownvalues(typ, dst)
	case hi != 0:
		slots = ownpointers(s, s.objIndex(dst)).fastForward(dst-lo, dst+size)
	case s == nil:
		ownbulkglobal(dst, src, size)
		return
	case s.state.get() == mSpanInUse && s.base() <= dst && dst < s.limit:
		slots = s.typePointersOf(dst, size)
	default:
		ownClaimStats.untyped.Add(1)
		return
	}

	// Both the old and the new values may refer to the same objects.
	if src != 0 {
		ownclaimslots(slots, src-dst, dst+size, lo, hi)
	}
	for {
		var addr uintptr
		if slots, addr = slots.next(dst + size); addr == 0 {
			break
		}
		owngiveup(*(*uintptr)(unsafe.Pointer(addr)), lo, hi)
	}
}

// ownbulksrc is ownbulk for memory at dst that is zero.
//
//go:nosplit
func ownbulksrc(dst, src, size uintptr, typ *_type) {
	var lo, hi uintptr
	if self := ownfind(dst); self != nil {
		if ownismember(self) && ownmemberbulk(self, dst, src, size, typ, true) {
			return
		}
		s := spanOfUnchecked(dst)
		lo = s.objBase(dst)
		hi = lo + s.elemsize
	}
	ownclaimslots(ownvalues(typ, dst), src-dst, dst+size, lo, hi)
}

// ownclaimslots takes the claims for the slots, which are in an object from lo to
// hi if hi is not 0. Their new values are delta bytes away.
//
//go:nosplit
func ownclaimslots(slots typePointers, delta, limit, lo, hi uintptr) {
	for {
		var addr uintptr
		if slots, addr = slots.next(limit); addr == 0 {
			return
		}
		p := *(*uintptr)(unsafe.Pointer(addr + delta))
		if lo <= p && p < hi {
			continue
		}
		// This is ownretain, which would need more stack.
		if word := ownfind(p); word != nil {
			if n, ok := owntryadd(word); !ok {
				ownaddslow(p, word, n)
			}
		}
	}
}

// owngiveup gives up the claim that a slot has on p. The slot is in an object from
// lo to hi if hi is not 0.
//
//go:nosplit
func owngiveup(p, lo, hi uintptr) {
	if lo <= p && p < hi {
		return
	}
	owngive(unsafe.Pointer(p))
}

// ownbulkglobal is ownbulk for global variables of unknown type.
//
//go:nosplit
//go:noinline
func ownbulkglobal(dst, src, size uintptr) {
	systemstack(func() { ownbulkmodule(dst, src, size) }) // it needs much stack
}

//go:systemstack
func ownbulkmodule(dst, src, size uintptr) {
	for _, datap := range activeModules() {
		var start uintptr
		var bits *uint8
		if datap.data <= dst && dst < datap.edata {
			start, bits = datap.data, datap.gcdatamask.bytedata
		} else if datap.bss <= dst && dst < datap.ebss {
			start, bits = datap.bss, datap.gcbssmask.bytedata
		} else {
			continue
		}
		if src != 0 {
			for off := uintptr(0); off < size; off += goarch.PtrSize {
				if word := (dst + off - start) / goarch.PtrSize; *addb(bits, word/8)>>(word%8)&1 != 0 {
					ownretain(*(*unsafe.Pointer)(unsafe.Pointer(src + off)))
				}
			}
		}
		for off := uintptr(0); off < size; off += goarch.PtrSize {
			if word := (dst + off - start) / goarch.PtrSize; *addb(bits, word/8)>>(word%8)&1 != 0 {
				owngiveup(*(*uintptr)(unsafe.Pointer(dst + off)), 0, 0)
			}
		}
		return
	}
}

// ownreleasechan gives up the claims of the elements that are left in the buffer
// of c, which is idle. The memory of c is freed later.
func ownreleasechan(c *hchan) {
	if !c.elemtype.Pointers() {
		return
	}
	for ; c.qcount > 0; c.qcount-- {
		ownbulk(uintptr(chanbuf(c, c.recvx)), 0, c.elemtype.PtrBytes, c.elemtype)
		c.recvx++
		if c.recvx == c.dataqsiz {
			c.recvx = 0
		}
	}
}

// Drops.

// owndrain frees the dead objects of the calling goroutine, and what dies with
// them. If the goroutine could not be preempted by a signal here, it does nothing,
// and they wait for the next call.
//
//go:nosplit
func owndrain() {
	gp := getg()
	if gp.own.drop == 0 {
		return
	}
	mp := gp.m
	if gp != mp.curg {
		if mp.curg == nil && gp == mp.g0 && mp.locks == 0 && mp.mallocing == 0 && mp.p != 0 {
			for owndropbatch(gp) {
			}
		}
		return
	}
	for canPreemptM(mp) && mp.dying == 0 {
		var more bool
		systemstack(func() {
			more = owndropbatch(gp)
		})
		if !more {
			return
		}
		if gp.preempt {
			ownyield()
			mp = gp.m
		}
	}
}

// ownyield lets another goroutine run. A caller may be nosplit, so its stack
// must stay as it is. That is as for an asynchronous preemption.
//
//go:nosplit
func ownyield() {
	mcall(func(gp *g) {
		gp.asyncSafePoint = true
		if gp.preemptStop {
			preemptPark(gp)
		} else {
			gopreempt_m(gp)
		}
	})
	getg().asyncSafePoint = false
}

// owndropbatch frees some of the dead objects of gp. It reports whether there are
// more. It may have write barriers although schedule may not, since owndrain only
// calls it if there is a P.
//
//go:yeswritebarrierrec
//go:systemstack
func owndropbatch(gp *g) bool {
	for work := 0; gp.own.drop != 0; {
		if work >= ownDropBatch {
			return true
		}
		if d := gp.own.drop; d&ownIsRecord != 0 {
			r := (*ownRecord)(unsafe.Pointer(d &^ ownIsRecord))
			gp.own.drop = r.next
			work += owndroprecord(gp, r)
			continue
		}
		s := spanOfUnchecked(gp.own.drop)
		i := s.objIndex(gp.own.drop)
		gp.own.drop = *ownword(s, i) &^ ownDead
		work += owndropobject(gp, s, i, s.base()+i*s.elemsize)
	}
	return false
}

// owndropobject gives up the claims of the slots in a dead object, and frees it. It
// returns the number of objects and slots that it has looked at. If there are many
// slots, it puts the object back on the list of gp after some of them.
//
//go:systemstack
func owndropobject(gp *g, s *mspan, i, base uintptr) (work int) {
	p := unsafe.Pointer(base)
	size := s.elemsize
	const chunk = ownDropBatch * goarch.PtrSize
	slots, start, end := ownpointers(s, i), uintptr(0), size
	if size > chunk && s.nelems == 1 {
		start = *s.owndropped()
		end = min(start+chunk, size)
		slots = slots.fastForward(start, base+end)
	}

	if start == 0 {
		if s.getPinnerBits() != nil && isPinned(p) {
			ownbadrelease(p, "ownrelease: object is pinned")
		}
		if s.specials != nil && !ownendspecials(s, i, p) {
			return 1
		}
		if size >= ownMinMarked {
			if word, shift := s.ownmark(i); atomic.Load(word)>>shift&ownReleased != 0 {
				mark := atomic.Or32(word, ownReleased<<shift) >> shift & ownReleased
				ownreleasemarked(p, size, mark)
				return 1
			}
		}
	}

	work = 1
	for {
		var addr uintptr
		if slots, addr = slots.nextFast(); addr == 0 {
			if slots.typ == nil {
				break // the mask was all
			}
			if slots, addr = slots.next(base + end); addr == 0 {
				break
			}
		}
		work++
		owngiveup(*(*uintptr)(unsafe.Pointer(addr)), base, base+size)
	}
	if end < size {
		*s.owndropped() = end
		*ownword(s, i) = gp.own.drop | ownDead
		gp.own.drop = base
		return work
	}
	ownbeforefree(p, size)
	ownfreedead(s, i, p)
	return work
}

// ownendspecials deals with the special records of object i of s at p, which is
// dead. Its weak pointers become nil. If it has finalizers, each of them gets a claim,
// so the object lives on, and the result is false. An object without pointers can have
// several, since it may consist of small ones.
//
//go:systemstack
func ownendspecials(s *mspan, i uintptr, p unsafe.Pointer) bool {
	var list *special
	base, size := s.base(), s.elemsize
	start := uintptr(p) - base
	finalizers, weak := uintptr(0), false
	lock(&s.speciallock)
	iter := newSpecialsIter(s)
	for iter.valid() && iter.s.offset < start {
		iter.next()
	}
	for sp := iter.s; sp != nil && sp.offset < start+size; sp = sp.next {
		if sp.kind == _KindSpecialFinalizer {
			finalizers++
		}
	}
	for iter.valid() && iter.s.offset < start+size {
		switch iter.s.kind {
		case _KindSpecialWeakHandle:
			// Not later than here. See ownstrong.
			(*specialWeakHandle)(unsafe.Pointer(iter.s)).handle.Store(0)
			weak = true
		case _KindSpecialFinalizer:
		default:
			if finalizers > 0 {
				// It stays until the object is dead again.
				iter.next()
				continue
			}
		}
		sp := iter.unlinkAndNext()
		sp.next = list
		list = sp
	}
	if s.specials == nil {
		spanHasNoSpecials(s)
	}
	unlock(&s.speciallock)

	if weak {
		ownClaimStats.watched.Add(-1)
	}
	if finalizers > 0 {
		atomic.Storeuintptr(ownword(s, i), (finalizers-1)*ownClaim)
	}
	// From the first finalizer on, the object and s may be gone at any time.
	cleanup := false
	for list != nil {
		sp := list
		list = sp.next
		cleanup = cleanup || sp.kind == _KindSpecialCleanup
		var handle unsafe.Pointer
		if sp.kind == _KindSpecialWeakHandle {
			handle = unsafe.Pointer((*specialWeakHandle)(unsafe.Pointer(sp)).handle)
		}
		freeSpecial(sp, unsafe.Pointer(base+sp.offset), size)
		owngive(handle)
	}
	if cleanup {
		gcCleanups.publish()
	}
	return finalizers == 0
}

// publish makes the cleanups that this P has queued available. There is no end of
// a sweep phase that would do that.
func (q *cleanupQueue) publish() {
	mp := acquirem()
	pp := mp.p.ptr()
	if b := pp.cleanups; b != nil {
		pp.cleanups = nil
		q.full.push(&b.lfnode)
		q.addWork(1)
	}
	releasem(mp)
}

// ownreleasecleanup gives up the claims of a cleanup that has run or has been
// stopped.
func ownreleasecleanup(c cleanupFn) {
	ownrelease(*(*unsafe.Pointer)(unsafe.Pointer(&c.call)))
	ownrelease(unsafe.Pointer(c.fn))
	ownrelease(c.arg)
}

// ownretaincleanup takes the claims of a cleanup.
func ownretaincleanup(c cleanupFn) {
	ownretain(*(*unsafe.Pointer)(unsafe.Pointer(&c.call)))
	ownretain(unsafe.Pointer(c.fn))
	ownretain(c.arg)
}

// Weak pointers.

// ownwatch makes the object that p points into a watched one. The caller has a claim
// or a loan, and adds the special record of a weak pointer before that ends.
func ownwatch(p unsafe.Pointer) {
	word := ownfind(uintptr(p))
	if word == nil {
		return
	}
	for {
		n := atomic.Loaduintptr(word)
		if n&ownPermanent == ownPermanent || ownwatched(n) {
			return
		}
		if n&ownPermanent == ownMember {
			if ownmemberwatch(word) {
				return
			}
			continue
		}
		if n&ownPermanent != 0 {
			ownbadclaim(uintptr(p), "weak.Make: object is dead")
		}
		if atomic.Casuintptr(word, n, n+ownWatched) {
			ownClaimStats.watched.Add(1)
			return
		}
	}
}

// ownstrong returns the address in the handle u of a weak pointer, with a claim for
// the caller, or nil if the object is dead.
func ownstrong(u unsafe.Pointer) unsafe.Pointer {
	handle := (*atomic.Uintptr)(u)
	for {
		p := handle.Load()
		if p == 0 {
			return nil
		}
		// The object may be free by now, and s the record of any other span. It is
		// safe to lock nevertheless: a record is only used again as one, and
		// mspan.init leaves the lock alone.
		s := spanOf(p)
		if s == nil {
			if isGoPointerWithoutSpan(unsafe.Pointer(p)) {
				return unsafe.Pointer(p) // static data
			}
			return nil
		}
		mp := acquirem()
		lock(&s.speciallock)
		p = handle.Load()
		done := true
		if p != 0 {
			// The object is not free, and cannot be before the unlock, so it is in
			// s. See ownendspecials. It can be dead.
			if word := ownfind(p); word != nil {
				var alive bool
				alive, done = owntrystrong(word)
				if !alive {
					p = 0
				}
			}
		}
		unlock(&s.speciallock)
		releasem(mp)
		if done {
			return unsafe.Pointer(p)
		}
	}
}

// owntrystrong takes a claim on an object with a weak pointer, given its word. It
// reports whether the object was alive. If others get or give up claims all the time,
// done is false, and the caller tries again after it has released its lock.
func owntrystrong(word *uintptr) (alive, done bool) {
	for range ownStrongTries {
		n := atomic.Loaduintptr(word)
		if n&ownPermanent == ownPermanent {
			return true, true
		}
		if n&ownPermanent == ownMember {
			if alive, done = ownmemberstrong(word); done {
				return alive, true
			}
			continue
		}
		if !ownwatched(n) {
			return false, true
		}
		if atomic.Casuintptr(word, n, n+ownClaim) {
			return true, true
		}
	}
	return false, false
}

// Pinner.

// ownpin takes the claim of p.refs on ptr, which is going to be appended to it. It also
// makes room for that, since the old array would keep its claims.
func ownpin(p *pinner, ptr unsafe.Pointer) {
	ownretain(ptr)
	old := p.refs
	if len(old) < cap(old) {
		return
	}
	p.refs = make([]unsafe.Pointer, len(old), 2*cap(old))
	size := uintptr(len(old)) * goarch.PtrSize
	memmove(unsafe.Pointer(&p.refs[0]), unsafe.Pointer(&old[0]), size)
	memclrNoHeapPointers(unsafe.Pointer(&old[0]), size)
	if &old[0] != &p.refStore[0] {
		ownrelease(unsafe.Pointer(&old[0]))
	}
}

// ownunpin gives up the claims of p.refs and clears it.
func ownunpin(p *pinner) {
	for i, ptr := range p.refs {
		p.refs[i] = nil
		ownrelease(ptr)
	}
}

// Goroutines, defer and panic.

// ownsetproc takes the claim of the new goroutine newg on its function.
func ownsetproc(newg *g, fn *funcval) {
	ownretain(unsafe.Pointer(fn))
	newg.own.closure = fn
}

// ownendproc gives up what the calling goroutine has, since it ends.
func ownendproc() {
	gp := getg()
	// Goexit may end panics whose deferred calls were running.
	for p := gp._panic; p != nil; p = p.link {
		ownendpanic(p)
	}
	fn := gp.own.closure
	gp.own.closure = nil // the next goroutine may use the same g
	ownrelease(unsafe.Pointer(fn))
	ownstop()
}

// ownendcoro is for a coroutine that ends. coroexit does not return, so if Goexit or a
// panic has called it, this does what Goexit would do after the deferred calls.
func ownendcoro() {
	gp := getg()
	if gp._panic == nil {
		return
	}
	pc, sp := sys.GetCallerPC(), sys.GetCallerSP()
	systemstack(func() {
		ownunwind(gp, pc, sp, ^uintptr(0)) // all frames
	})
	ownendproc()
}

// An ownPanic is what a _panic has claims on, other than its arg. gopanic gets the
// claim on that from its caller.
type ownPanic struct {
	fn   *funcval // the deferred function that is running, or nil
	link *_panic  // see ownG.returns
}

// ownstartdefer moves the claim on fn from a _defer to p, since the _defer is used
// again before fn is called. The functions that make a _defer take the claim.
// Compiled code has none on the closures of open-coded defers for p to take.
func ownstartdefer(p *_panic, fn func()) {
	p.own.fn = *(**funcval)(unsafe.Pointer(&fn))
	if p.deferreturn {
		gp := getg()
		p.own.link = gp.own.returns
		gp.own.returns = (*_panic)(noescape(unsafe.Pointer(p)))
	}
}

// ownenddefer gives up the claim that p has on a deferred function, which is done.
func ownenddefer(p *_panic) {
	fn := p.own.fn
	p.own.fn = nil
	if gp := getg(); gp.own.returns == p {
		gp.own.returns = p.own.link
	}
	ownrelease(unsafe.Pointer(fn))
}

// ownendpanic gives up all claims of p, which is done.
func ownendpanic(p *_panic) {
	arg := efaceOf(&p.arg).data
	p.arg = nil
	ownrelease(arg)
	ownenddefer(p)
}

// ownpanictext panics with err. It gives up the claim on text, a new string that err
// has another claim on.
func ownpanictext(err any, text string) {
	ownrelease(unsafe.Pointer(unsafe.StringData(text)))
	panic(err)
}

// ownunwind gives up the claims of the frames of gp that a panic or Goexit ends. The
// first one has the given pc and sp. The frame with the stack pointer to goes on, if
// there is one, but only with the code after its deferred calls. It loses the claims
// that this code does not know of.
//
// This must not happen earlier, since deferred functions can use the variables of all
// these frames.
//
//go:systemstack
func ownunwind(gp *g, pc, sp, to uintptr) {
	// The calls of deferreturn that end too.
	p := gp.own.returns
	for ; p != nil && uintptr(unsafe.Pointer(p)) < to; p = p.own.link {
		owngiveup(uintptr(unsafe.Pointer(p.own.fn)), 0, 0)
		p.own.fn = nil
	}
	gp.own.returns = p

	var u unwinder
	for u.initAt(pc, sp, 0, gp, 0); u.valid() && u.frame.sp <= to; u.next() {
		frame := &u.frame
		vars, words := ownframevars(frame.fn)
		if frame.sp == to {
			vars = vars[:words]
		}
		for i := range vars {
			p, mask := ownframevar(frame, &vars[i])
			for j := range uintptr(mask.n) {
				if mask.ptrbit(j) == 0 {
					continue
				}
				slot := (*uintptr)(add(p, j*goarch.PtrSize))
				if old := *slot; old != 0 {
					*slot = 0
					owngiveup(old, 0, 0)
				}
			}
		}
	}
}

// ownframevars returns the variables in a frame of f that have claims, if f can
// panic. The first words of them are variables that the compiler has added for this
// purpose. They are nil whenever they have no claim. See cmd/compile/internal/ssa/claimwords.go
// and emitClaimInfo in cmd/compile/internal/liveness/plive.go.
func ownframevars(f funcInfo) (vars []stackObjectRecord, words uintptr) {
	info := (*[2]uintptr)(funcdata(f, abi.FUNCDATA_ClaimInfo))
	if info == nil {
		return nil, 0
	}
	return unsafe.Slice((*stackObjectRecord)(add(unsafe.Pointer(info), unsafe.Sizeof(*info))), info[0]), info[1]
}

// ownframevar returns the address of variable r of the frame, and where it has
// pointers.
func ownframevar(frame *stkframe, r *stackObjectRecord) (p unsafe.Pointer, mask bitvector) {
	base := frame.varp
	if r.off >= 0 {
		base = frame.argp
	}
	size, bits := r.gcdata()
	return unsafe.Pointer(base + uintptr(r.off)), bitvector{int32(size / goarch.PtrSize), bits}
}

// ownadjustframe adjusts the pointers in the variables of ownframevars after the
// stack has moved. The stack maps do not have them where only ownunwind uses them.
// Adjusting a pointer again does no harm.
func ownadjustframe(frame *stkframe, adjinfo *adjustinfo) {
	vars, _ := ownframevars(frame.fn)
	for i := range vars {
		// As in adjustframe, the frame may not have been allocated yet.
		if p, mask := ownframevar(frame, &vars[i]); uintptr(p) >= frame.sp {
			adjustpointers(p, &mask, adjinfo, funcInfo{})
		}
	}
}

// ownadjustreturns is what adjustpanics does, for gp.own.returns.
func ownadjustreturns(gp *g, adjinfo *adjustinfo) {
	adjustpointer(adjinfo, unsafe.Pointer(&gp.own.returns))
}

// Timers.

// ownreleasetimerarg gives up the claims that newTimer has taken on the function and
// the argument of a timer. They stay as they are. The timer may be locked.
//
// If the argument is the channel of the timer, both are only freed together, but
// the channel must be able to lose its last claim before that. So this happens
// when the timer has no claim itself any more, and otherwise when it is idle.
func ownreleasetimerarg(t *timer) {
	owngiveup(*(*uintptr)(unsafe.Pointer(&t.f)), 0, 0)
	owngiveup(uintptr(efaceOf(&t.arg).data), 0, 0)
}

// An ownFuncTimer is what the memory of a timer from time.AfterFunc looks like for claims.
// Its argument is the function, which often refers to the object that has the timer. All of
// them can only be freed together, so the timer can be in a family.
type ownFuncTimer struct {
	_   [ownTimerArg]byte
	arg unsafe.Pointer
	_   [max(unsafe.Sizeof(timeTimer{}), ownMinMarked) - ownTimerArg - goarch.PtrSize]byte
}

// ownTimerArg is the offset of the pointer in timeTimer.arg.
const ownTimerArg = unsafe.Offsetof(timeTimer{}.timer) + unsafe.Offsetof(timer{}.arg) + goarch.PtrSize

// timerClaims is another bit for timer.state. If it is set, the timer has a claim on itself
// while it is pending, since the runtime is going to call its function.
const timerClaims uint8 = 0x40

// ownnewfunctimer allocates a timer with a function.
func ownnewfunctimer() *timeTimer {
	typ := abi.TypeFor[ownFuncTimer]()
	p := mallocgc(typ.Size_, typ, true)
	ownsetmark(p, ownTimer)
	return (*timeTimer)(p)
}

// ownjointimer prepares such a timer, which has got a claim on arg.
func ownjointimer(t *timeTimer, arg any) {
	const path = 1 << (ownTimerArg / goarch.PtrSize)
	t.state |= timerClaims
	t.arg = arg
	ownjoin(unsafe.Pointer(t), path, path)
}

// ownhasclaim reports whether t has a claim on itself while it is pending. This never
// changes, so the caller needs no lock.
func ownhasclaim(t *timer) bool { return t.state&timerClaims != 0 }

// owngrowtimers makes room for another timer in ts.heap. It does what append would do, but
// takes no claims on the timers. They have none from the old array either.
func owngrowtimers(ts *timers) {
	if len(ts.heap) < cap(ts.heap) {
		return
	}
	heap := make([]timerWhen, len(ts.heap), max(2*cap(ts.heap), 8))
	if len(heap) != 0 {
		memmove(unsafe.Pointer(&heap[0]), unsafe.Pointer(&ts.heap[0]), uintptr(len(heap))*unsafe.Sizeof(timerWhen{}))
	}
	ts.heap = heap
}

// Pointer atomics.

// An ownOldChunk has pointers whose claims wait for a grace period.
type ownOldChunk struct {
	_    sys.NotInHeap
	next *ownOldChunk
	n    uintptr
	p    [62]uintptr
}

// An ownOlds is what a P knows about such pointers.
type ownOlds struct {
	chunk *ownOldChunk
}

const (
	ownOldsWake  = 16  // full chunks for which ownreclaimer frees them
	ownOldsLimit = 256 // waiting chunks with which a goroutine that adds to them has to wait too

	// ownOldsAge is the time in nanoseconds after which ownreclaimer also frees
	// fewer. A single old pointer can keep any number of objects.
	ownOldsAge = 100e6
)

// ownOldChunks has the full chunks of all Ps, and free ones.
var ownOldChunks struct {
	lock mutex // a leaf lock
	full *ownOldChunk
	free *ownOldChunk
	n    atomic.Int64 // number of full ones, to read without the lock
	wait atomic.Int64 // the same, with those that ownfreeolds has not freed yet

	// since is a time before which no pointer was added that is still in a
	// chunk, or 0 if there is none.
	since atomic.Int64
}

// ownswapptr atomically stores new in *slot and returns the old value. The slot
// gets a claim on new. The one on the old value ends after a grace period. If
// result is set, the caller also gets a claim on the old value.
//
//go:nosplit
func ownswapptr(slot *unsafe.Pointer, new unsafe.Pointer, result bool) unsafe.Pointer {
	return ownswapslot(slot, new, result, false)
}

// owncasptr is the same for a compare-and-swap operation.
//
//go:nosplit
func owncasptr(slot *unsafe.Pointer, old, new unsafe.Pointer) bool {
	return owncasslot(slot, old, new, false)
}

// Compiled code calls the next three functions for the methods of atomic.Pointer. Nobody
// can read such a slot but by ownloadptr. So the claim on the old value can end at once,
// unless ownloading says otherwise.

//go:linkname ownstoretyped
//go:nosplit
func ownstoretyped(slot *unsafe.Pointer, new unsafe.Pointer) {
	owndrain()
	ownswapslot(slot, new, false, true)
}

//go:linkname ownswaptyped
//go:nosplit
func ownswaptyped(slot *unsafe.Pointer, new unsafe.Pointer) unsafe.Pointer {
	owndrain()
	return ownswapslot(slot, new, true, true)
}

//go:linkname owncastyped
//go:nosplit
func owncastyped(slot *unsafe.Pointer, old, new unsafe.Pointer) bool {
	owndrain()
	return owncasslot(slot, old, new, true)
}

// ownswapslot is ownswapptr. typed says that slot is only read by ownloadptr.
//
//go:nosplit
func ownswapslot(slot *unsafe.Pointer, new unsafe.Pointer, result, typed bool) unsafe.Pointer {
	_ = *slot // panic before taking a claim
	self := ownfind(uintptr(unsafe.Pointer(slot)))
	var old unsafe.Pointer
	done := false
	if ownismember(self) {
		var found uintptr
		found, _, done = ownmemberswap(self, (*uintptr)(unsafe.Pointer(slot)), 0, uintptr(new), false)
		old = unsafe.Pointer(found)
	}
	if !done {
		if w := ownfind(uintptr(new)); w != nil && w != self {
			ownadd(w, uintptr(new))
		}
		old = unsafe.Pointer(sync_atomic_SwapUintptr((*uintptr)(noescape(unsafe.Pointer(slot))), uintptr(new)))
	}
	w := ownfind(uintptr(old))
	switch {
	case w == nil:
	case result && w != self && typed && !ownloading(slot):
		// The caller gets the claim of the slot.
	default:
		if result {
			ownadd(w, uintptr(old))
		}
		if w != self {
			ownendslot(slot, old, w, typed)
		}
	}
	return old
}

// owncasslot is owncasptr. typed is as for ownswapslot.
//
//go:nosplit
func owncasslot(slot *unsafe.Pointer, old, new unsafe.Pointer, typed bool) bool {
	_ = *slot // as in ownswapslot
	self := ownfind(uintptr(unsafe.Pointer(slot)))
	if ownismember(self) {
		if _, swapped, done := ownmemberswap(self, (*uintptr)(unsafe.Pointer(slot)), uintptr(old), uintptr(new), true); done {
			if w := ownfind(uintptr(old)); swapped && w != nil && w != self {
				ownendslot(slot, old, w, typed)
			}
			return swapped
		}
	}
	w := ownfind(uintptr(new))
	if w == self {
		w = nil
	}
	if w != nil {
		ownadd(w, uintptr(new))
	}
	if !sync_atomic_CompareAndSwapUintptr((*uintptr)(noescape(unsafe.Pointer(slot))), uintptr(old), uintptr(new)) {
		if w != nil {
			ownsub(w, uintptr(new))
		}
		return false
	}
	if w := ownfind(uintptr(old)); w != nil && w != self {
		ownendslot(slot, old, w, typed)
	}
	return true
}

// ownendslot gives up the claim of slot on old, which has the word w and is not in the
// slot any more.
//
//go:nosplit
func ownendslot(slot *unsafe.Pointer, old unsafe.Pointer, w *uintptr, typed bool) {
	if typed && !ownloading(slot) {
		ownsub(w, uintptr(old))
	} else {
		ownretireclaim(old)
	}
}

// ownloading reports whether an ownloadptr that has found the old value of slot may not
// have its claim yet. The caller has replaced the value by an operation that is
// sequentially consistent, as is that by which ownloadptr says what it is going to load.
// So one that this function does not see finds the new value.
//
//go:nosplit
func ownloading(slot *unsafe.Pointer) bool {
	for _, pp := range allp {
		for n := 0; atomic.Loaduintptr(&pp.own.loading) == uintptr(unsafe.Pointer(slot)); n++ {
			if n == ownLoadSpins {
				return true
			}
		}
	}
	return false
}

// ownretireclaim gives up a claim on p when each P has been at a safe point.
//
//go:nosplit
func ownretireclaim(p unsafe.Pointer) {
	if atomic.Loaduintptr(ownfind(uintptr(p)))&ownPermanent == ownPermanent {
		return
	}
	systemstack(func() {
		mp, c := owncache()
		b := c.olds.chunk
		if b == nil {
			b = ownnewchunk()
			c.olds.chunk = b
			if ownOldChunks.since.Load() == 0 {
				ownOldChunks.since.CompareAndSwap(0, nanotime())
			}
		}
		b.p[b.n] = uintptr(p)
		b.n++
		if b.n == uintptr(len(b.p)) {
			ownpublisholds(&c.olds)
		}
		releasem(mp)
		if ownOldChunks.n.Load() >= ownOldsWake {
			ownwakereclaimer()
		}
	})
	for ownOldChunks.wait.Load() >= ownOldsLimit {
		// The one who frees them is a goroutine that waits for nothing but
		// safe points.
		if gp := getg(); gp != gp.m.curg || !canPreemptM(gp.m) {
			break
		}
		ownyield()
	}
}

// ownnewchunk returns an empty chunk.
func ownnewchunk() *ownOldChunk {
	lock(&ownOldChunks.lock)
	b := ownOldChunks.free
	if b != nil {
		ownOldChunks.free = b.next
	}
	unlock(&ownOldChunks.lock)
	if b == nil {
		b = (*ownOldChunk)(persistentalloc(unsafe.Sizeof(ownOldChunk{}), goarch.PtrSize, &memstats.other_sys))
	}
	b.next, b.n = nil, 0
	return b
}

// ownpublisholds moves the chunk of a P to ownOldChunks. The caller must own o.
func ownpublisholds(o *ownOlds) {
	b := o.chunk
	if b == nil || b.n == 0 {
		return
	}
	o.chunk = nil
	lock(&ownOldChunks.lock)
	b.next = ownOldChunks.full
	ownOldChunks.full = b
	ownOldChunks.n.Add(1)
	ownOldChunks.wait.Add(1)
	unlock(&ownOldChunks.lock)
}

// owntakeolds returns the full chunks, for ownfreeolds after a grace period.
func owntakeolds() *ownOldChunk {
	lock(&ownOldChunks.lock)
	list := ownOldChunks.full
	ownOldChunks.full = nil
	ownOldChunks.n.Store(0)
	unlock(&ownOldChunks.lock)
	return list
}

// ownfreeolds gives up the claims in the given chunks. It must be called on a user
// stack without holding any locks.
func ownfreeolds(list *ownOldChunk) {
	for list != nil {
		b := list
		list = b.next
		for _, p := range b.p[:b.n] {
			ownrelease(unsafe.Pointer(p))
		}
		lock(&ownOldChunks.lock)
		b.next = ownOldChunks.free
		ownOldChunks.free = b
		ownOldChunks.wait.Add(-1)
		unlock(&ownOldChunks.lock)
	}
}

// ownReclaimer is the state of the goroutine that calls ownreclaim. A program may
// give up claims where it cannot wait for a grace period.
var ownReclaimer struct {
	lock mutex
	g    *g
	idle bool
	due  atomic.Bool

	// drops has lists as in ownG.drop; see ownabandon. The first ndrops are in use.
	drops  [32]uintptr
	ndrops int
}

// ownabandon does what ownstop would do for gp, which has been in a system call for some
// time and can stay there. It runs without a P, so the reclaimer frees the dead objects.
// The caller makes sure that gp does not go on meanwhile.
//
//go:systemstack
func ownabandon(gp *g) {
	if gp.own.downs.n == 0 && gp.own.orphans.n == 0 && gp.own.drop == 0 {
		return
	}
	ownsettleorphans(gp)
	ownsettledowns(gp, nil)
	r := &ownReclaimer
	lock(&r.lock)
	taken := gp.own.drop != 0 && r.ndrops < len(r.drops)
	if taken {
		r.drops[r.ndrops] = gp.own.drop
		r.ndrops++
		gp.own.drop = 0
	}
	unlock(&r.lock)
	if taken {
		ownwakereclaimer()
	}
}

// ownstartreclaimer starts the goroutine.
func ownstartreclaimer() {
	owncheckexperiments()
	go ownreclaimer()
}

func ownreclaimer() {
	r := &ownReclaimer
	r.g = getg()
	for {
		lock(&r.lock)
		if !r.due.Load() {
			r.idle = true
			goparkunlock(&r.lock, waitReasonForceGCIdle, traceBlockSystemGoroutine, 1)
			continue
		}
		r.due.Store(false)
		for r.ndrops != 0 {
			r.ndrops--
			r.g.own.drop = r.drops[r.ndrops]
			unlock(&r.lock)
			ownstop()
			lock(&r.lock)
		}
		unlock(&r.lock)
		if ownoldswait(nanotime()) == 0 {
			ownpublishall()
		}
		ownreclaim(0)
	}
}

// ownoldswait returns how long sysmon may sleep before it has to wake the
// reclaimer because of the age of the chunks.
func ownoldswait(now int64) int64 {
	since := ownOldChunks.since.Load()
	if since == 0 {
		return maxWhen
	}
	return max(since+ownOldsAge-now, 0)
}

// ownpublishall moves the chunks of all Ps to ownOldChunks.
func ownpublishall() {
	semacquire(&worldsema)
	// A P that gets a chunk from now on sets the time again.
	ownOldChunks.since.Store(0)
	forEachP(waitReasonFlushProcCaches, func(pp *p) { ownretirewait(pp.id) })
	// See ownflush.
	mp := acquirem()
	semrelease1(&worldsema, true, 0)
	releasem(mp)
}

// ownwakereclaimer makes the goroutine call ownreclaim. The caller must not hold any
// locks.
func ownwakereclaimer() {
	r := &ownReclaimer
	if r.due.Load() {
		return
	}
	var list gList
	lock(&r.lock)
	r.due.Store(true)
	if r.idle {
		r.idle = false
		list.push(r.g)
	}
	unlock(&r.lock)
	injectglist(&list)
}

// Values that functions of the runtime return.

// ownclaimed returns p with a claim for the caller. Functions use it for a result
// that is not new.
//
//go:nosplit
func ownclaimed(p unsafe.Pointer) unsafe.Pointer {
	ownretain(p)
	return p
}

// CallersFrames takes a slice of PC values returned by [Callers] and
// prepares to return function/file/line information.
// Do not change the slice until you are done with the [Frames].
func CallersFrames(callers []uintptr) *Frames {
	ownretain(unsafe.Pointer(unsafe.SliceData(callers))) // for f
	f := &Frames{callers: callers}
	f.frames = f.frameStore[:0]
	return f
}

// Stack returns the stack trace associated with the record,
// a prefix of r.Stack0.
func (r *StackRecord) Stack() []uintptr {
	return ownstack(unsafe.Pointer(r), &r.Stack0)
}

// Stack returns the stack trace associated with the record,
// a prefix of r.Stack0.
func (r *MemProfileRecord) Stack() []uintptr {
	return ownstack(unsafe.Pointer(r), &r.Stack0)
}

// ownstack returns the part of stack, which is in the record r, before the first 0.
func ownstack(r unsafe.Pointer, stack *[32]uintptr) []uintptr {
	ownretain(r) // for the result
	for i, v := range stack {
		if v == 0 {
			return stack[:i]
		}
	}
	return stack[:]
}

func (e plainError) Error() string {
	ownretain(unsafe.Pointer(unsafe.StringData(string(e)))) // for the result
	return string(e)
}

// ownendframe gives up the claims of a result of [Frames.Next].
func ownendframe(f Frame) {
	// Everything else is static.
	ownrelease(unsafe.Pointer(unsafe.StringData(f.Function)))
}

// owncaller returns the first frame of pcs, on which it gives up a claim.
func owncaller(pcs []uintptr) (pc uintptr, file string, line int) {
	ci := CallersFrames(pcs)
	f, _ := ci.Next()
	ownendframe(f)
	ownrelease(unsafe.Pointer(ci))
	ownrelease(unsafe.Pointer(unsafe.SliceData(pcs)))
	return f.PC, f.File, f.Line
}

// owncheckexperiments stops the program if it is built with something that this
// file does not support.
func owncheckexperiments() {
	if raceenabled || msanenabled || asanenabled {
		throw("goownership.claims does not support the race detector and sanitizers")
	}
	if goexperiment.Arenas {
		throw("goownership.claims does not support arenas")
	}
}
