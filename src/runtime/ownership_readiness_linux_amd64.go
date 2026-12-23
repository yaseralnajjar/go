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

// A digital search tree over Linux descriptor numbers. Both child
// positions index the dense poll vector. Zero denotes a missing child
// since position zero, the root, can never be a child.
type ownershipPollLinks [2]uint32

//go:noescape
func ownershipSysPpoll(fds *ownershipPollFD, n int, timeout *timespec) int

// The scheduler is the sole writer. The vector has one entry per
// distinct descriptor, in first-arrival order. Its capacity depends
// on the number of waiting Gs, never the descriptor numbers.
type ownershipPollSet struct {
	wait     gQueue
	deadline uint64 // earliest finite wait in the queue
	// Only arrivals can change the queue between probes. The first
	// packed waiters already have valid entry indices. The last
	// of those waiters links to the first new arrival.
	packed int
	used   int // distinct descriptors among the packed waiters
	last   guintptr
	retry  ownershipPollRetry
	inline [ownershipQueueLimit]ownershipPollFD
	links  [ownershipQueueLimit]ownershipPollLinks
}

// A zero-time ppoll walks the whole descriptor vector in the kernel.
// When the set is unchanged and the scheduler has other work, spread
// a miss over one dispatch per cache line of pollfds. Cap the interval
// at 16 turns and 16 microseconds, and never skip a due deadline.
// The turn bound applies even if consecutive clock samples coincide.
type ownershipPollRetry struct {
	until uint64
	left  uint8
}

const ownershipPollBatch = 64 / int(ownershipPollBytes)

//go:nosplit
func (r *ownershipPollRetry) miss(used int, now, deadline uint64) {
	r.left = uint8(min((used-1)/ownershipPollBatch, 15))
	r.until = now + 16000
	if deadline != 0 && deadline < r.until {
		r.until = deadline
	}
}

//go:nosplit
func (r *ownershipPollRetry) skip(now uint64) bool {
	if r.left == 0 || now >= r.until {
		return false
	}
	r.left--
	return true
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
func ownershipPollBuffer(n int) (*ownershipPollFD, *ownershipPollLinks, int) {
	if n <= 0 || n > ownershipabi.MaxWorkerID+1 {
		ownershipFatal()
	}
	if n <= ownershipQueueLimit {
		return &ownershipHandoff.polls.inline[0], &ownershipHandoff.polls.links[0], 1
	}
	k := uint(sys.Len64(uint64(n-2))-1) & 31
	block := ownershipWorkerBlocks[k]
	if block == nil {
		ownershipFatal()
	}
	fds := add(unsafe.Pointer(block), ownershipWorkerSlotBytes<<k)
	links := add(fds, ((2<<k)+1)*ownershipPollBytes)
	return (*ownershipPollFD)(fds), (*ownershipPollLinks)(links), (1 << k) + 2
}

// Find or insert fd in first-arrival order. Each step consumes one
// bit, so even adversarial descriptor numbers take at most 31 edges.
// Only the active prefix is initialized. The caller reserves one entry
// per waiter, hence even a fresh descriptor always fits at used.
//
//go:nosplit
//go:noinline
func ownershipPollIndex(fds *ownershipPollFD, links *ownershipPollLinks, used int, fd int32) int {
	if used != 0 {
		i := 0
		for bit := uint32(0); ; bit++ {
			entry := (*ownershipPollFD)(add(unsafe.Pointer(fds), uintptr(i)*ownershipPollBytes))
			if entry.fd == fd {
				return i
			}
			if bit >= 31 {
				ownershipFatal()
			}
			node := (*ownershipPollLinks)(add(unsafe.Pointer(links), uintptr(i)*ownershipLinkBytes))
			edge := &node[uint32(fd)>>bit&1]
			if *edge == 0 {
				*edge = uint32(used)
				break
			}
			next := int(*edge)
			if next <= i || next >= used {
				ownershipFatal()
			}
			i = next
		}
	}
	entry := (*ownershipPollFD)(add(unsafe.Pointer(fds), uintptr(used)*ownershipPollBytes))
	*entry = ownershipPollFD{fd: fd, events: 1} // POLLIN
	*(*ownershipPollLinks)(add(unsafe.Pointer(links), uintptr(used)*ownershipLinkBytes)) = ownershipPollLinks{}
	return used
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipQueuePoll(gp *g, interest ownershipInterest) {
	fd := interest.fd
	q := &ownershipHandoff.polls
	if interest.entry < 0 || fd == 0 || fd > ownershipMaxFD+1 || gp.schedlink != 0 || q.wait.tail == gp.guintptr() {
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
	// An arrival invalidates the miss even for a duplicate descriptor.
	// Never postpone an idle wait or a handoff to blocking calls.
	if !idle && !direct && q.packed == count && q.retry.left != 0 && q.retry.skip(ownershipNow()) {
		return
	}
	q.retry = ownershipPollRetry{}
	fds, links, first := ownershipPollBuffer(count)
	used := 0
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
			used = q.used
		}
		for i := start; i < count; i++ {
			gp := link.ptr()
			if gp == nil {
				ownershipFatal()
			}
			slot := ownershipPollSlot(gp)
			index := ownershipPollIndex(fds, links, used, int32(slot.fd-1))
			slot.entry = int32(index)
			if index == used {
				used++
			}
			link = gp.schedlink
		}
		if link != 0 || start > count || used <= 0 || used > count {
			ownershipFatal()
		}
		q.packed, q.last, q.used = count, q.wait.tail, used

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
		n := ownershipSysPpoll(fds, used, timeout)
		batch := !idle && used > ownershipPollBatch && n == 0
		if q.deadline != 0 || batch {
			now = ownershipNow()
		}
		if n == 0 && (q.deadline == 0 || now < q.deadline) {
			if batch {
				q.retry.miss(used, now, q.deadline)
			}
			return
		}
		direct = n < 0
	}
	// Wake every interested G, including duplicate registrations.
	// Unready Gs keep their original relative order.
	// Forget the prefix before unlinking any G, including on error.
	q.packed, q.last, q.used = 0, 0, 0
	q.deadline = 0
	for i := 0; i < count; i++ {
		gp := q.wait.pop()
		gp.schedlink = 0
		slot := ownershipPollSlot(gp)
		if !direct {
			if uint(slot.entry) >= uint(used) {
				ownershipFatal()
			}
			entry := (*ownershipPollFD)(add(unsafe.Pointer(fds), uintptr(slot.entry)*ownershipPollBytes))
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
			*slot = ownershipInterest{}
			if expired {
				slot.entry = -1
			}
		}
		ownershipReady(gp)
	}
}
