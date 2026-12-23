// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"internal/runtime/sys"
	"unsafe"
)

// Linux struct pollfd. The kernel writes only revents.
type ownershipPollFD struct {
	fd              int32
	events, revents int16
}

//go:noescape
func ownershipSysPpoll(fds *ownershipPollFD, n int, timeout *timespec) int

// The scheduler is the sole writer. The scratch vector is indexed by
// queue position, so its size depends on the number of waiting Gs,
// independent of descriptor numbers and the process descriptor limit.
type ownershipPollSet struct {
	wait     gQueue
	deadline uint64 // earliest finite wait in the queue
	// Only arrivals can change the queue between probes. The first
	// packed waiters already have entries in queue order. The last
	// of those waiters links to the first new arrival.
	packed int
	last   guintptr
	inline [ownershipQueueLimit]ownershipPollFD
}

// With n waiters at least n-1 workers have launched. The block
// containing worker n-1 (slot n-2) therefore exists. Its scratch
// vector holds at least n entries even if later blocks exist too.
// Return the smallest queue size using this same vector. Crossing
// that boundary invalidates the whole prefix. Never save a pointer
// to the scratch storage across dispatch or worker retirement.
//
//go:nosplit
//go:noinline
func ownershipPollBuffer(n int) (*ownershipPollFD, int) {
	if n <= 0 || n > ownershipabi.MaxWorkerID+1 {
		ownershipFatal()
	}
	if n <= ownershipQueueLimit {
		return &ownershipHandoff.polls.inline[0], 1
	}
	k := uint(sys.Len64(uint64(n-2))-1) & 31
	block := ownershipWorkerBlocks[k]
	if block == nil {
		ownershipFatal()
	}
	return (*ownershipPollFD)(add(unsafe.Pointer(block), ownershipWorkerSlotBytes<<k)), (1 << k) + 2
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipQueuePoll(gp *g, interest ownershipInterest) {
	fd := interest.fd
	q := &ownershipHandoff.polls
	if interest.expired || fd == 0 || fd > ownershipMaxFD+1 || gp.schedlink != 0 || q.wait.tail == gp.guintptr() {
		ownershipFatal()
	}
	if t := interest.deadline; t != 0 && (q.deadline == 0 || t < q.deadline) {
		q.deadline = t
	}
	q.wait.pushBack(gp)
}

// An epoll instance itself becomes readable when events are available.
// Waiting on that descriptor neither consumes an edge nor requires
// installing a private descriptor in the application's descriptor table.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipPollFiles(idle, direct bool) {
	h := &ownershipHandoff
	q := &h.polls
	count := int(q.wait.size)
	fds, first := ownershipPollBuffer(count)
	// Return all calls to the direct path before collecting any
	// competing file job. Its completion signals a futex, and it
	// could have closed or replaced a descriptor in the set.
	var now uint64
	if !direct {
		// A queued G cannot change its interest. Linux ppoll leaves
		// fd and events intact and overwrites revents on success.
		start, link := 0, q.wait.head
		if q.packed >= first {
			start, link = q.packed, q.last.ptr().schedlink
		}
		for i := start; i < count; i++ {
			gp := link.ptr()
			if gp == nil {
				ownershipFatal()
			}
			slot := ownershipPollSlot(gp)
			entry := (*ownershipPollFD)(add(unsafe.Pointer(fds), uintptr(i)*ownershipPollBytes))
			*entry = ownershipPollFD{fd: int32(slot.fd - 1), events: 1} // POLLIN
			link = gp.schedlink
		}
		if link != 0 || start > count {
			ownershipFatal()
		}
		q.packed, q.last = count, q.wait.tail

		// Sample the clock after packing, immediately before the wait.
		var tv timespec
		timeout := &tv
		if idle {
			timeout = nil
			deadline := q.deadline
			if id := h.timers.root; id != 0 {
				_, box := ownershipTimerSlot(id)
				if deadline == 0 || box.word < deadline {
					deadline = box.word
				}
			}
			if deadline != 0 {
				timeout = &tv
				if t := ownershipNow(); t < deadline {
					tv.setNsec(int64(deadline - t))
				}
			}
		}
		n := ownershipSysPpoll(fds, count, timeout)
		if q.deadline != 0 {
			now = ownershipNow()
		}
		if n == 0 && (q.deadline == 0 || now < q.deadline) {
			return
		}
		direct = n < 0
	}
	// Wake every interested G, including duplicate registrations.
	// Unready Gs keep their original relative order.
	// Forget the prefix before unlinking any G, including on error.
	q.packed, q.last = 0, 0
	q.deadline = 0
	for i := 0; i < count; i++ {
		gp := q.wait.pop()
		gp.schedlink = 0
		slot := ownershipPollSlot(gp)
		if !direct {
			entry := (*ownershipPollFD)(add(unsafe.Pointer(fds), uintptr(i)*ownershipPollBytes))
			if entry.fd != int32(slot.fd-1) {
				ownershipFatal()
			}
			// Do not let a stale notification from another waiter
			// restart the timeout. Once the deadline has passed the
			// caller must leave the queue even on a busy descriptor.
			expired := slot.deadline != 0 && slot.deadline <= now
			if !expired && entry.revents == 0 {
				ownershipQueuePoll(gp, *slot)
				continue
			}
			*slot = ownershipInterest{expired: expired}
		}
		ownershipReady(gp)
	}
}
