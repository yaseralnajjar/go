// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && goownership.claims

package runtime

import (
	"internal/runtime/gc"
	"unsafe"
)

// For the assembly code: p>>ownPageShift&ownPageMask is the offset of the ownPage for
// p in the entries of its arena.
const (
	ownPageShift = gc.PageShift - 4
	ownPageMask  = (pagesPerArena - 1) << 4
	_            = uint(1<<4-unsafe.Sizeof(ownPage{})) + uint(unsafe.Sizeof(ownPage{})-1<<4)
)

// ownretain takes a claim on the object that p points into, if any. The caller
// must know that somebody else keeps a claim meanwhile.
//
//go:linkname ownretain
//go:noescape
func ownretain(p unsafe.Pointer)

// ownrelease gives up a claim on the object that p points into, if any. If the
// caller can be preempted, all dead objects of the goroutine are free when it
// returns.
//
//go:linkname ownrelease
//go:noescape
func ownrelease(p unsafe.Pointer)

// owngive is ownrelease for a caller that must not free anything now.
//
//go:noescape
func owngive(p unsafe.Pointer)

// loaded says that the P does not load any more. The processor does not let others see
// this before the claim that ownloadptr has taken.
//
//go:nosplit
func (own *ownP) loaded() { own.loading = 0 }

// These do what the assembly code of the functions above leaves to them. If word is
// not nil, it is the word of the object, and n is its value as in ownaddslow and
// ownsubslow. Otherwise n is 0 if the caller did not find the object.
//
// They do not call ownadd and ownsub, whose frames would be too much for a nosplit stack.

//go:nosplit
func ownretainslow(p uintptr, word *uintptr, n uintptr) {
	if word == nil {
		if word = ownfindslow(p); word == nil {
			return
		}
		var ok bool
		if n, ok = owntryadd(word); ok {
			return
		}
	}
	ownaddslow(p, word, n)
}

//go:nosplit
func owngiveslow(p uintptr, word *uintptr, n uintptr) {
	if word == nil {
		if n != 0 {
			return
		}
		if word = ownfindslow(p); word == nil {
			return
		}
		var ok bool
		if n, ok = owntrysub(word); ok {
			return
		}
	}
	ownsubslow(word, p, n)
}

//go:nosplit
func ownreleaseslow(p uintptr, word *uintptr, n uintptr) {
	owngiveslow(p, word, n)
	owndrain()
}
