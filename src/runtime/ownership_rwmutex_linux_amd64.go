// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// The low bits count active readers. A writer reserves the high bit
// before waiting for the current readers. This prevents a stream of
// new readers from delaying a writer that has already claimed the lock.
// Each holder stays on its M until release. The compiler rules out
// scheduler handoffs and panics and requires a strictly increasing
// order for nested acquisitions, including read locks.
const (
	ownershipWriter  uint32 = 1 << 31
	ownershipWaiters uint32 = 1 << 30
	ownershipReaders        = ownershipWaiters - 1
)

// Set the wake obligation before sleeping. If the count or the holder
// changes, the comparison in futex prevents sleeping on the old state.
// Both kinds of waiter use the same queue. On a transition we must wake
// everyone, since a single wake could miss the draining writer.
//
//go:nosplit
//go:noinline
func ownershipRWMutexWait(state *uint32, old uint32) {
	s := old | ownershipWaiters
	if old != s && !atomic.Cas(state, old, s) {
		return
	}
	r := futex(unsafe.Pointer(state), _FUTEX_WAIT_PRIVATE, s, nil, nil, 0)
	if r != 0 && r != -_EINTR && r != -_EAGAIN {
		ownershipFatal()
	}
}

//go:nosplit
//go:noinline
func ownershipRWMutexWake(state *uint32) {
	if futex(unsafe.Pointer(state), _FUTEX_WAKE_PRIVATE, 1<<31-1, nil, nil, 0) < 0 {
		ownershipFatal()
	}
}

//go:nosplit
func ownershipRWMutexRLock(state *uint32, try bool) bool {
	for {
		s := atomic.Load(state)
		if s&ownershipWriter != 0 {
			if try {
				return false
			}
			ownershipRWMutexWait(state, s)
			continue
		}
		if s >= ownershipReaders {
			ownershipFatal()
		}
		if atomic.Cas(state, s, s+1) {
			return true
		}
	}
}

//go:nosplit
func ownershipRWMutexRUnlock(state *uint32) {
	s := atomic.Xadd(state, -1)
	if s&ownershipReaders == ownershipReaders {
		ownershipFatal()
	}
	if s == ownershipWriter|ownershipWaiters {
		ownershipRWMutexWake(state)
	}
}

//go:nosplit
func ownershipRWMutexLock(state *uint32, try bool) bool {
	if try {
		return atomic.Cas(state, 0, ownershipWriter)
	}
	for {
		s := atomic.Load(state)
		if s&ownershipWriter != 0 {
			ownershipRWMutexWait(state, s)
			continue
		}
		if atomic.Cas(state, s, s|ownershipWriter) {
			break
		}
	}
	for {
		s := atomic.Load(state)
		if s&ownershipReaders == 0 {
			return true
		}
		ownershipRWMutexWait(state, s)
	}
}

//go:nosplit
func ownershipRWMutexUnlock(state *uint32) {
	switch atomic.Xchg(state, 0) {
	case ownershipWriter:
	case ownershipWriter | ownershipWaiters:
		ownershipRWMutexWake(state)
	default:
		ownershipFatal()
	}
}
