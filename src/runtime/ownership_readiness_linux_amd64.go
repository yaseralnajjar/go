// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

const ownershipFDSetSize = 1024

// Only the scheduler touches this queue. The union of the read masks
// can be reused until at least one waiter leaves. The kernel modifies
// the scratch copy, including on timeout.
type ownershipPollSet struct {
	wait          gQueue
	deadline      uint64 // earliest finite wait in the queue
	nfd           int
	read, scratch [ownershipFDSetSize / 64]uint64
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipQueuePoll(gp *g, interest ownershipInterest) {
	fd := interest.fd
	q := &ownershipHandoff.polls
	if interest.expired || fd == 0 || fd > ownershipFDSetSize || gp.schedlink != 0 || q.wait.tail == gp.guintptr() {
		ownershipFatal()
	}
	if t := interest.deadline; t != 0 && (q.deadline == 0 || t < q.deadline) {
		q.deadline = t
	}
	q.nfd = max(q.nfd, int(fd))
	i := fd - 1
	q.read[i/64&15] |= 1 << (i % 64)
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
	if q.nfd <= 0 || q.nfd > ownershipFDSetSize || q.wait.size <= 0 {
		ownershipFatal()
	}
	// Return all calls to the direct path before collecting any
	// competing file job. Its completion signals a futex, and it
	// could have closed or replaced a descriptor in the set.
	var now uint64
	if !direct {
		var tv timeval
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
					us := (deadline-t-1)/1000 + 1
					tv.tv_sec, tv.tv_usec = int64(us/1e6), int64(us%1e6)
				}
			}
		}
		for i := 0; i < (q.nfd+63)/64; i++ {
			q.scratch[i&15] = q.read[i&15]
		}
		n := ownershipSysSelect(q.nfd, unsafe.Pointer(&q.scratch), nil, nil, unsafe.Pointer(timeout))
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
	for i := 0; i < (q.nfd+63)/64; i++ {
		q.read[i&15] = 0
	}
	q.nfd, q.deadline = 0, 0
	for n := q.wait.size; n > 0; n-- {
		gp := q.wait.pop()
		gp.schedlink = 0
		slot := ownershipPollSlot(gp)
		i := slot.fd - 1
		if i >= ownershipFDSetSize {
			ownershipFatal()
		}
		if !direct {
			// Do not let a stale notification from another waiter
			// restart the timeout. Once the deadline has passed the
			// caller must leave the queue even on a busy descriptor.
			expired := slot.deadline != 0 && slot.deadline <= now
			if !expired && q.scratch[i/64&15]&(1<<(i%64)) == 0 {
				ownershipQueuePoll(gp, *slot)
				continue
			}
			*slot = ownershipInterest{expired: expired}
		}
		ownershipReady(gp)
	}
}
