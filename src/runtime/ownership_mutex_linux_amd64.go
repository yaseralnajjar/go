// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// A holder cannot yield its M and can wait only on a higher-ranked mutex.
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
	for first := true; ; first = false {
		// Give a short critical section a chance to finish without a
		// syscall. Use the ordinary runtime's spin budget and stop as
		// soon as another waiter has marked the lock contended.
		for range mutexActiveSpinCount {
			if atomic.Load(state) != 1 {
				break
			}
			procyieldAsm(mutexActiveSpinSize)
		}

		// Only a new arrival may acquire without a wake obligation.
		// After a wait, even a spurious wake must preserve the chain.
		// Avoid an exchange if another waiter already marked the lock.
		if first && atomic.Load(state) == 0 && atomic.Cas(state, 0, 1) {
			return
		}
		if atomic.Load(state) != 2 && atomic.Xchg(state, 2) == 0 {
			return
		}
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

// No operand evaluation runs between these two calls. A checked worker
// can only wait for a writer on a different M, never for a parked G.
var ownershipOutput uint32

//go:nosplit
//go:noinline
func ownershipPrintLock() { ownershipMutexLock(&ownershipOutput) }

//go:nosplit
//go:noinline
func ownershipPrintUnlock() { ownershipMutexUnlock(&ownershipOutput) }
