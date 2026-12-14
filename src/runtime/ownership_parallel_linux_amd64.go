// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"internal/runtime/atomic"
	"unsafe"
)

const (
	// The scheduler runs the first launch on its own M.
	ownershipBatchSize   = 4
	ownershipHelpers     = ownershipBatchSize - 1
	ownershipThreadFlags = cloneFlags | _CLONE_SETTLS | _CLONE_PARENT_SETTID | _CLONE_CHILD_CLEARTID
	ownershipSystemStack = ownershipabi.StackSize
)

// Only g0 uses the fixed system stack. The dispatched G already has
// its own guarded stack. No queue, P or channel is shared between Ms.
// Linux clears tid and wakes its futex after the child stops executing.
type ownershipThread struct {
	thread m
	system g
	tid    uint32
	job    uint32 // zero while idle, a worker ID, or ownershipStop
	stack  [ownershipSystemStack / 8]uint64
}

var ownershipAux [ownershipHelpers]ownershipThread

//go:nosplit
func ownershipOnHelper() bool {
	offset := uintptr(unsafe.Pointer(getg().m)) - uintptr(unsafe.Pointer(&ownershipAux))
	return offset < unsafe.Sizeof(ownershipAux)
}

func ownershipFork(index uint) bool
func ownershipJoin(index uint)

// Only a new launch or a worker parked explicitly at a loop boundary
// can run on an auxiliary M. Main cannot execute again before the join.
// If Linux cannot start a thread, the initialized G stays runnable for
// dispatch on this M. The queue order and ownership effects are unchanged.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipTryParallel(current, next *g, launched uint64, index uint) bool {
	if next == nil || next == &ownershipMainG {
		return false
	}
	slot := (next.goid - 1) & ownershipWorkerMask
	if next == current || next.goid == 0 || next.goid > launched || next != &ownershipWorkerG[slot] ||
		atomic.Load(ownershipStatus(next)) != _Grunnable {
		ownershipFatal()
	}
	own := &ownershipHandoff.worker[slot]
	if next.stack.lo == 0 {
		if ownershipHandoff.compute&(uint64(1)<<slot) == 0 {
			return false
		}
		if own.state != ownershipIdle || own.payload != nil {
			ownershipFatal()
		}
		atomic.Store(ownershipStatus(next), _Gidle)
		ownershipStartWorker(next)
	} else if own.state != ownershipComputing {
		return false
	}
	if index >= ownershipHelpers {
		ownershipFatal()
	}
	t := &ownershipAux[index%ownershipHelpers]
	id := uint32(next.goid)
	if t.tid != 0 {
		ownershipSignalThread(t, 0, id)
		return true
	}
	// No other thread can observe this slot until clone succeeds.
	atomic.Store(&t.job, id)
	if ownershipFork(index) {
		return true
	}
	atomic.Store(&t.job, 0)
	return false
}

// ownershipCompute yields at an independent computation boundary. A
// dispatch consumes the queued request before a later iteration can
// publish another. A helper already has its own M and keeps running.
//
// Cancellation resumes the worker only to drop its current owners.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipCompute() bool {
	gp := getg()
	slot := (gp.goid - 1) & ownershipWorkerMask
	own := &ownershipHandoff.worker[slot]
	if gp != &ownershipWorkerG[slot] || own.state != ownershipIdle || own.payload != nil {
		ownershipFatal()
	}
	if ownershipOnHelper() {
		return false
	}
	own.state = ownershipComputing
	ownershipPark(_Grunnable)
	if own.state == ownershipCancelled {
		return true
	}
	if own.state != ownershipComputing {
		ownershipFatal()
	}
	own.state = ownershipIdle
	return false
}

// The primary M is the only submitter. Each helper runs at most one
// G per batch, then returns to its own g0 and acknowledges completion.
// A worker ID refers to a permanent slot. No pointer into a user stack
// crosses the thread boundary.
const ownershipStop = ^uint32(0)

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipServe(t *ownershipThread) {
	for {
		id := ownershipWaitThread(t, 0)
		if id == ownershipStop {
			return
		}
		gp := &ownershipWorkerG[(id-1)&ownershipWorkerMask]
		if gp.goid != uint64(id) {
			ownershipFatal()
		}
		ownershipDispatch(gp)
		// The scheduler can take the G back as soon as it observes
		// zero. Do not touch gp again until another submission.
		ownershipSignalThread(t, id, 0)
	}
}

// The atomic transition publishes the G or its completed state. The
// futex only avoids spinning. Exactly one peer can be asleep, and its
// wait checks the same expected value in the kernel.
//
//go:nosplit
//go:noinline
func ownershipSignalThread(t *ownershipThread, old, next uint32) {
	if !atomic.Cas(&t.job, old, next) {
		ownershipFatal()
	}
	if futex(unsafe.Pointer(&t.job), _FUTEX_WAKE_PRIVATE, 1, nil, nil, 0) < 0 {
		ownershipFatal()
	}
}

//go:nosplit
//go:noinline
func ownershipWaitThread(t *ownershipThread, old uint32) uint32 {
	for {
		if job := atomic.Load(&t.job); job != old {
			return job
		}
		r := futex(unsafe.Pointer(&t.job), _FUTEX_WAIT_PRIVATE, old, nil, nil, 0)
		if r != 0 && r != -_EINTR && r != -_EAGAIN {
			ownershipFatal()
		}
	}
}

// End the pool only between batches. A completed job gives back the G,
// but only the kernel's clear_child_tid gives back the M and g0 stack.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipStopThreads() {
	for i := range ownershipAux {
		t := &ownershipAux[i]
		if t.tid != 0 {
			ownershipSignalThread(t, 0, ownershipStop)
			ownershipJoin(uint(i))
		}
	}
}
