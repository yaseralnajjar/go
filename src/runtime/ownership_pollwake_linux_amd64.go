// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi"
	"internal/runtime/atomic"
	"unsafe"
)

// A file completion and a descriptor event can both end an idle wait.
// Use the same non-terminating signal as Go's asynchronous preemption.
// Only the initial M can receive it, and only inside the kernel's ppoll
// wait. No private descriptor can alias an application fd.
var ownershipPollWake struct {
	mask  uint64       // inherited mask, restored atomically during ppoll
	pid   int32        // scheduler's thread ID, zero for timed retries
	armed atomic.Int32 // publish the ID only while the scheduler can sleep in ppoll
}

//go:noescape
func ownershipSysBlockPoll(set, old *uint64) int
func ownershipSysPollPID() int32
func ownershipSysNotifyPoll(pid int32) int
func ownershipSysPollInterrupt()

//go:noescape
func ownershipSysWaitPoll(fds *ownershipPollFD, n int, timeout *timespec, mask *uint64) int

// Run before the first clone. All helpers inherit the blocked mask.
// Preserve inherited signal policies. Keep the timed wait on hosts
// that do not permit directed notifications.
//
//go:nosplit
//go:noinline
func ownershipInitPollWake() {
	const bit uint64 = 1 << (_SIGURG - 1)
	var action sigactiont
	const size = unsafe.Sizeof(action.sa_mask)
	if rt_sigaction(_SIGURG, nil, &action, size) != 0 || action.sa_handler != 0 {
		return
	}
	block := bit
	w := &ownershipPollWake
	if ownershipSysBlockPoll(&block, &w.mask) != 0 || w.mask&bit != 0 {
		return
	}
	// Check directed delivery before any helper relies on it. The
	// pending signal can cause one harmless early return from ppoll.
	pid := ownershipSysPollPID()
	if pid <= 0 || ownershipSysNotifyPoll(pid) != 0 {
		return
	}
	action = sigactiont{
		sa_handler:  abi.FuncPCABIInternal(ownershipSysPollInterrupt),
		sa_flags:    _SA_RESTORER,
		sa_restorer: abi.FuncPCABI0(sigreturn__sigaction),
	}
	if rt_sigaction(_SIGURG, &action, nil, size) == 0 {
		w.pid = pid
	}
}

// The scheduler calls this only after a successful empty probe. The
// vector remains private until all processor loans have been returned.
// A helper that completes before arming changes the word observed by
// the second load. A later one leaves a pending signal or interrupts
// ppoll. Recheck the word after disarming before waiting on the futex.
//
//go:nosplit
//go:noinline
func ownershipWaitMixed(fds *ownershipPollFD, used int, deadline uint64) {
	w := &ownershipPollWake
	var tv timespec
	var timeout *timespec
	if deadline != 0 {
		now := ownershipNow()
		if now >= deadline {
			return
		}
		tv.setNsec(int64(deadline - now))
		timeout = &tv
	}
	w.armed.Store(w.pid)
	if uint32(ownershipFileDone.Load()) != ownershipFileRunning {
		// Readiness is a hint. The scheduler must probe again after the
		// borrowers return, even if the wait was interrupted by a signal.
		if n := ownershipSysWaitPoll(fds, used, timeout, &w.mask); n < 0 && n != -_EINTR {
			// Some hosts accept the unmasked probe but reject the mask.
			// Re-enter the scheduler and use timed probes from now on.
			w.pid = 0
		}
	}
	w.armed.Store(0)
}
