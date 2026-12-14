// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// The checked program cannot suspend or park while holding the lock.
// Only a different OS thread can own a contended lock. State 0 means
// unlocked, 1 means locked and 2 means locked with possible waiters.
// A waiter that acquires by exchange keeps the obligation to wake a
// successor. The kernel tests for 2 before sleeping to avoid lost wakes.
//
//go:nosplit
func ownershipMutexLock(state *uint32) {
	if atomic.Cas(state, 0, 1) {
		return
	}
	for atomic.Xchg(state, 2) != 0 {
		r := futex(unsafe.Pointer(state), _FUTEX_WAIT_PRIVATE, 2, nil, nil, 0)
		if r != 0 && r != -_EINTR && r != -_EAGAIN {
			ownershipFatal()
		}
	}
}

//go:nosplit
func ownershipMutexUnlock(state *uint32) {
	switch atomic.Xchg(state, 0) {
	case 1:
		return
	case 2:
		if futex(unsafe.Pointer(state), _FUTEX_WAKE_PRIVATE, 1, nil, nil, 0) < 0 {
			ownershipFatal()
		}
	default:
		ownershipWrite("fatal error: sync: unlock of unlocked mutex\n")
		ownershipFatal()
	}
}
