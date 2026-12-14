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
	stack  [ownershipSystemStack / 8]uint64
}

var ownershipAux [ownershipHelpers]ownershipThread

//go:nosplit
func ownershipOnHelper() bool {
	offset := uintptr(unsafe.Pointer(getg().m)) - uintptr(unsafe.Pointer(&ownershipAux))
	return offset < unsafe.Sizeof(ownershipAux)
}

func ownershipFork(gp *g, index uint) bool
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
	return ownershipFork(next, index)
}

// ownershipCompute yields at most once per worker, with no channel
// operation pending. Its stack and all live owners stay with the G.
// The first subsequent channel operation returns to the scheduler's M.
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
