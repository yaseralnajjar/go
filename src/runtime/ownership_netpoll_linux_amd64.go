// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "internal/runtime/atomic"

// A notification can race the interval between a descriptor snapshot
// and the scheduler taking the waiting G. Only the scheduler publishes
// changes. A stale ticket causes the caller to recheck its own state.
// Already parked operations wake only for their descriptor and direction.
var ownershipPollSequence atomic.Uint64

//go:nosplit
//go:noinline
func ownershipPollTicket() uint64 {
	return ownershipPollSequence.Load()
}

const (
	ownershipPollRead  int16 = 1
	ownershipPollWrite int16 = 4
	// A descriptor lock wait has no kernel events.
	ownershipPollControl int16 = -1 << 15
)

// Translate the modes used by internal/poll to Linux poll events.
//
//go:nosplit
//go:noinline
func ownershipPollMode(mode int) int16 {
	switch mode {
	case 'x': // close also releases waiters queued behind an active operation
		return ownershipPollRead | ownershipPollWrite | ownershipPollControl
	case 'c':
		return ownershipPollControl
	case 'r':
		return ownershipPollRead
	case 'w':
		return ownershipPollWrite
	case 'r' + 'w':
		return ownershipPollRead | ownershipPollWrite
	}
	ownershipFatal()
	return 0
}

// The caller retains a descriptor reference until the wait returns.
// Neither a buffer nor a pointer into the caller's frame is published.
// A wake is a hint. Recheck the closing flag, deadline and syscall.
//
//go:nosplit
//go:noinline
func ownershipPollWait(fd, mode int, ns int64, ticket uint64) int {
	valid := uint(fd) <= ownershipMaxFD && ns >= 0
	events := ownershipPollMode(mode)
	if ownershipSerial {
		if !valid {
			return pollErrNotPollable
		}
		if events == ownershipPollControl {
			ownershipFatal()
		}
		var ts timespec
		var timeout *timespec
		if ns > 0 {
			ts.setNsec(ns)
			timeout = &ts
		}
		p := ownershipPollFD{fd: int32(fd), events: events}
		if n := ownershipSysPpoll(&p, 1, timeout); n < 0 && n != -_EINTR {
			return pollErrNotPollable
		}
		return 0
	}
	var deadline uint64
	if ns > 0 {
		deadline = ownershipNow() + uint64(ns)
	}
	slot := ownershipPollSlot(getg())
	// The compiler relies on this handoff even for a rejected wait.
	*slot = ownershipInterest{}
	if valid {
		*slot = ownershipInterest{fd: uint32(fd + 1), events: events, deadline: deadline, ticket: ticket}
	}
	ownershipImmediateFile()
	ownershipEndFile()
	// A scheduler error cannot turn this cancellable wait into a
	// blocking syscall. Report the failure to the descriptor owner.
	failed := !valid || slot.fd != 0
	*slot = ownershipInterest{}
	if failed {
		return pollErrNotPollable
	}
	return 0
}

//go:nosplit
//go:noinline
func ownershipPollNotify(fd, mode int) {
	if ownershipSerial || uint(fd) > ownershipMaxFD {
		return
	}
	slot := ownershipPollSlot(getg())
	*slot = ownershipInterest{fd: uint32(fd + 1), events: ownershipPollMode(mode), notify: true}
	ownershipImmediateFile()
	ownershipEndFile()
}

// Registration and invalidation are serialized at the same point as
// epoll and select submission. A forced deadline reuses the normal
// ready path, including queue order and invalidation of packed indices.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipPollSubmit(q *ownershipPollSet, slot *ownershipInterest) bool {
	if slot.events == 0 {
		return slot.fd != 0
	}
	if !slot.notify {
		if slot.ticket == ownershipPollSequence.Load() {
			return true
		}
	} else {
		if ownershipPollSequence.Add(1) == 0 {
			ownershipFatal()
		}
		for link := q.wait.head; link != 0; link = link.ptr().schedlink {
			wait := ownershipPollSlot(link.ptr())
			if wait.fd == slot.fd && wait.events&slot.events != 0 {
				wait.deadline = 1
				q.deadline = 1
			}
		}
	}
	*slot = ownershipInterest{}
	return false
}
