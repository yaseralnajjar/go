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

// Only an unstarted worker can run on an auxiliary M. All launch records
// are already immutable. Main cannot execute again before the join.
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
	if next.stack.lo != 0 || ownershipHandoff.compute&(uint64(1)<<slot) == 0 {
		return false
	}
	own := &ownershipHandoff.worker[slot]
	if own.state != ownershipIdle || own.payload != nil {
		ownershipFatal()
	}
	atomic.Store(ownershipStatus(next), _Gidle)
	ownershipStartWorker(next)
	return ownershipFork(next, index)
}
