// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/syscall/linux"
	"unsafe"
)

// Keep the netpoll record and the checked syscall layout in sync.
var _ [12]byte = [unsafe.Sizeof(linux.EpollEvent{})]byte{}

func ownershipSysEpollCreate1(flag int) int

//go:noescape
func ownershipSysEpollCtl(epfd, op, fd int, event *linux.EpollEvent) int

//go:noescape
func ownershipSysEpollWait(epfd int, events []linux.EpollEvent, msec int) int

//go:nosplit
func ownershipEpollCreate1FD(flag int, table string) (int, string, string) {
	ownershipImmediateFile()
	n := ownershipSysEpollCreate1(flag)
	ownershipEndFile()
	return ownershipFileResult(n, ownershipMaxFD, table)
}

//go:nosplit
func ownershipEpollCtlFD(epfd, op, fd int, event *linux.EpollEvent, table string) (string, string) {
	ownershipImmediateFile()
	n := ownershipSysEpollCtl(epfd, op, fd, event)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

// Encoded epoll descriptors occupy [1, 1<<31]. A larger value
// records the width of a private select mask, including width zero.
const ownershipSelectBase = ownershipMaxFD + 2

// Keep the descriptor in the same stable record as its G. No event
// buffer or pointer into a suspended frame enters the poll set.
type ownershipInterest struct {
	ticket   uint64 // poll generation before the descriptor snapshot
	events   int16  // nonzero only for internal/poll
	notify   bool   // invalidate parked operations in these directions
	deadline uint64 // absolute monotonic time, zero for an indefinite wait
	fd       uint32 // encoded descriptor or mask width while queued
	entry    int32  // shared poll vector position, -1 after expiration
}

var ownershipMainInterest ownershipInterest

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipPollSlot(gp *g) *ownershipInterest {
	if gp == &ownershipMainG {
		return &ownershipMainInterest
	}
	w := ownershipWorkerAt(gp.goid - 1)
	if gp != &w.g {
		ownershipFatal()
	}
	return &w.interest
}

// Probe first so the kernel checks the descriptor and vector even when
// there is nothing to read. Only the caller consumes events. Another
// waiter may have consumed a notification since the scheduler woke us.
//
//go:nosplit
func ownershipEpollWaitFD(epfd int, events []linux.EpollEvent, msec int, table string) (int, string, string) {
	var slot *ownershipInterest
	var deadline uint64
	if timeout := int32(msec); timeout != 0 && uint(epfd) <= ownershipMaxFD && !ownershipSerial {
		slot = ownershipPollSlot(getg())
		if timeout > 0 {
			deadline = ownershipNow() + uint64(timeout)*1e6
		}
		msec = 0
	}
	for {
		ownershipWaitPoll(msec == 0)
		// After a handoff the call may have waited for a helper.
		// Only the unspent part of the original timeout remains.
		if slot == nil && deadline != 0 {
			now := ownershipNow()
			msec = 0
			if deadline > now {
				msec = int((deadline-now-1)/1e6 + 1)
			}
		}
		n := ownershipSysEpollWait(epfd, events, msec)
		if slot != nil && n == 0 {
			*slot = ownershipInterest{fd: uint32(epfd + 1), deadline: deadline}
		}
		ownershipEndFile()
		if slot == nil || n != 0 {
			return ownershipFileResult(n, len(events), table)
		}
		if slot.entry < 0 {
			// As in epoll_wait, make one final check for events racing
			// the timeout. A miss here must return, never rearm.
			*slot = ownershipInterest{}
			slot = nil
			deadline = 0
			continue
		}
		// A failed shared wait hands the call back to the kernel.
		if slot.fd != 0 {
			*slot = ownershipInterest{}
			slot = nil
			msec = -1
		}
	}
}
