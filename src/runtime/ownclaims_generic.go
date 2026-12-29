// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && goownership.claims && !amd64

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// ownretain takes a claim on the object that p points into, if any. The caller
// must know that somebody else keeps a claim meanwhile.
//
//go:linkname ownretain
//go:nosplit
func ownretain(p unsafe.Pointer) {
	if word := ownfind(uintptr(p)); word != nil {
		ownadd(word, uintptr(p))
	}
}

// ownrelease gives up a claim on the object that p points into, if any. If the
// caller can be preempted, all dead objects of the goroutine are free when it
// returns.
//
//go:linkname ownrelease
//go:nosplit
func ownrelease(p unsafe.Pointer) {
	owngive(p)
	owndrain()
}

// owngive is ownrelease for a caller that must not free anything now.
//
//go:nosplit
func owngive(p unsafe.Pointer) {
	if word := ownfind(uintptr(p)); word != nil {
		ownsub(word, uintptr(p))
	}
}

// loaded says that the P does not load any more. Others must not see this before the
// claim that ownloadptr has taken.
//
//go:nosplit
func (own *ownP) loaded() { atomic.Storeuintptr(&own.loading, 0) }
