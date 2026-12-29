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

// Inline scratch covers up to FD_SETSIZE workers and main plus
// the union of the descriptor masks, independent of the largest fd.
const ownershipInlinePoll = 2*ownershipFDSetSize + 1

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
	bits   ownershipPollBits
	inline [ownershipInlinePoll]ownershipPollFD
	links  [ownershipInlinePoll]ownershipPollLinks
}

// A zero-time ppoll walks the whole descriptor vector in the kernel.
// While the scheduler has other work, spread a miss over one dispatch
// per cache line of pollfds in the last probe. Cap the interval
// at 16 turns and 16 microseconds, and never skip a due deadline.
// The turn bound applies even if consecutive clock samples coincide.
type ownershipPollRetry struct {
	until uint64
	delay uint32 // idle retry interval when a file helper can wake the scheduler
	left  uint8
}

const ownershipPollBatch = 64 / int(ownershipPollBytes)

//go:nosplit
func (r *ownershipPollRetry) miss(used int, now uint64) {
	r.left = uint8(min((used-1)/ownershipPollBatch, 15))
	r.until = now + 16000
}

//go:nosplit
func (r *ownershipPollRetry) skip(now, deadline uint64) bool {
	if r.left == 0 || now >= r.until || deadline != 0 && now >= deadline {
		return false
	}
	r.left--
	return true
}

// If directed signals are unavailable, Linux cannot atomically wait
// on both the completion word and the readiness vector.
// Sleep on the completion word so a helper can always recall the P.
// Recheck the descriptors after 16 µs at first, backing off to 1 ms
// while nothing changes. Keep one absolute time across interrupted
// futex waits. An empty descriptor set needs no periodic probes.
//
//go:nosplit
func (r *ownershipPollRetry) idle(now uint64, previous uint32) {
	r.delay = min(max(previous*2, 16000), 1000000)
	r.until = now + uint64(r.delay)
}

// Both sleep paths must respect the same application deadlines.
// Only an idle mixed wait adds a scheduler deadline.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWaitDeadline() uint64 {
	h := &ownershipHandoff
	q := &h.polls
	deadline := q.deadline
	if q.retry.delay != 0 && (deadline == 0 || q.retry.until < deadline) {
		deadline = q.retry.until
	}
	if id := h.timers.root; id != 0 {
		_, box := ownershipTimerSlot(id)
		if deadline == 0 || box.word < deadline {
			deadline = box.word
		}
	}
	return deadline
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
	if ownershipPollCapacity(uintptr(n)) == 0 {
		return &ownershipHandoff.polls.inline[0], &ownershipHandoff.polls.links[0], 1
	}
	k := uint(sys.Len64(uint64(n-2))-1) & 31
	block := ownershipWorkerBlocks[k]
	if block == nil {
		ownershipFatal()
	}
	capacity := ownershipPollCapacity(2<<k + 1)
	if capacity == 0 {
		ownershipFatal()
	}
	fds := add(unsafe.Pointer(block), (ownershipWorkerBytes+ownershipScratchBytes())<<k)
	links := add(fds, capacity*ownershipPollBytes)
	return (*ownershipPollFD)(fds), (*ownershipPollLinks)(links), (1 << k) + 2
}

// Find or insert fd in first-arrival order. Each step consumes one
// bit, so even adversarial descriptor numbers take at most 31 edges.
// Merge all requested event classes for a shared descriptor.
//
//go:nosplit
//go:noinline
func ownershipPollIndex(fds *ownershipPollFD, links *ownershipPollLinks, used int, fd int32, events int16) int {
	if events == 0 {
		ownershipFatal()
	}
	if used != 0 {
		i := 0
		for bit := uint32(0); ; bit++ {
			entry := (*ownershipPollFD)(add(unsafe.Pointer(fds), uintptr(i)*ownershipPollBytes))
			if entry.fd == fd {
				entry.events |= events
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
	*entry = ownershipPollFD{fd: fd, events: events}
	*(*ownershipPollLinks)(add(unsafe.Pointer(links), uintptr(used)*ownershipLinkBytes)) = ownershipPollLinks{}
	return used
}

// Linux fs/select.c readiness classes. ppoll always reports ERR, HUP
// and NVAL even if no caller requested them.
const (
	ownershipReadEvents   = 0x001 | 0x040 | 0x080 // IN, RDNORM, RDBAND
	ownershipWriteEvents  = 0x004 | 0x100 | 0x200 // OUT, WRNORM, WRBAND
	ownershipExceptEvents = 0x002                 // PRI
	ownershipPollErr      = 0x008
	ownershipPollHup      = 0x010
	ownershipPollErrors   = ownershipPollErr | ownershipPollHup | 0x020 // NVAL
)

// While packing, bits records the union of the select masks already
// in the vector. Once the prefix is discarded the same storage can
// describe readiness for this dispatch. In either phase only active
// words belong to the current set. No suspended frame is referenced.
type ownershipPollBits struct {
	active uint64
	words  [ownershipSetWords]struct{ read, write, except, terminal uint64 }
}

// Pack only requested bits. Each descriptor occurs once in the
// kernel vector, even if many callers wait for different events.
//
//go:nosplit
//go:noinline
func ownershipPollGroup(seen *ownershipPollBits, m *ownershipMasks, nfd int, fds *ownershipPollFD, links *ownershipPollLinks, used int) int {
	for i := 0; i < (nfd+63)/64; i++ {
		j := i & (ownershipSetWords - 1)
		r, w, e := m[j], m[j+ownershipSetWords], m[j+2*ownershipSetWords]
		if r|w|e == 0 {
			continue
		}
		// Clip before recording the union. A later waiter may have
		// the same last word but a larger descriptor limit.
		if left := nfd - i*64; left < 64 {
			mask := (uint64(1) << uint(left)) - 1
			r, w, e = r&mask, w&mask, e&mask
		}
		word := uint64(1) << uint(j)
		prior := &seen.words[j]
		if seen.active&word == 0 {
			seen.active |= word
			prior.read, prior.write, prior.except = r, w, e
		} else {
			// Each descriptor can add each event class only once.
			r, w, e = r&^prior.read, w&^prior.write, e&^prior.except
			prior.read |= r
			prior.write |= w
			prior.except |= e
		}
		bits := r | w | e
		for ; bits != 0; bits &= bits - 1 {
			bit := sys.TrailingZeros64(bits)
			mask := uint64(1) << uint(bit)
			var events int16
			if r&mask != 0 {
				events |= ownershipReadEvents
			}
			if w&mask != 0 {
				events |= ownershipWriteEvents
			}
			if e&mask != 0 {
				events |= ownershipExceptEvents
			}
			if ownershipPollIndex(fds, links, used, int32(i*64+bit), events) == used {
				used++
			}
		}
	}
	return used
}

// Transpose a successful poll once into the callers' bit positions.
// The packed prefix has been invalidated before this point.
//
//go:nosplit
//go:noinline
func ownershipPollProject(r *ownershipPollBits, fds *ownershipPollFD, used, remaining int) {
	r.active = 0
	// Linux counts pollfd entries with nonzero revents, including
	// terminal events and epoll descriptors outside FD_SETSIZE.
	// Stop at the last reported entry even for a large sparse vector.
	for i := 0; remaining > 0; i++ {
		if i >= used {
			ownershipFatal()
		}
		p := (*ownershipPollFD)(add(unsafe.Pointer(fds), uintptr(i)*ownershipPollBytes))
		events := p.revents
		if events == 0 {
			continue
		}
		remaining--
		if uint32(p.fd) >= ownershipFDSetSize {
			continue
		}
		j := uint32(p.fd) >> 6
		word := uint64(1) << j
		w := &r.words[j&(ownershipSetWords-1)]
		if r.active&word == 0 {
			r.active |= word
			w.read, w.write, w.except, w.terminal = 0, 0, 0, 0
		}
		bit := uint64(1) << (uint32(p.fd) & 63)
		// Linux select reports a hangup as readable (EOF) and
		// errors as both readable and writable. Neither is PRI.
		if events&(ownershipReadEvents|ownershipPollHup|ownershipPollErr) != 0 {
			w.read |= bit
		}
		if events&(ownershipWriteEvents|ownershipPollErr) != 0 {
			w.write |= bit
		}
		if events&ownershipExceptEvents != 0 {
			w.except |= bit
		}
		if events&ownershipPollErrors != 0 {
			w.terminal |= bit
		}
	}
}

// Any matching class warrants an immediate select on the caller's
// private sets. Only hand off a blocking call if there is a terminal
// event but no match anywhere, for example HUP on an exception-only
// wait. Repeating ppoll in that case would spin.
//
//go:nosplit
//go:noinline
func ownershipPollMatch(r *ownershipPollBits, m *ownershipMasks, nfd int) (bool, bool) {
	var terminal uint64
	for active := r.active; active != 0; active &= active - 1 {
		j := sys.TrailingZeros64(active) & (ownershipSetWords - 1)
		left := nfd - j*64
		if left <= 0 {
			break
		}
		w := &r.words[j]
		read, write, except := m[j], m[j+ownershipSetWords], m[j+2*ownershipSetWords]
		if left < 64 {
			mask := (uint64(1) << uint(left)) - 1
			read, write, except = read&mask, write&mask, except&mask
		}
		if read&w.read|write&w.write|except&w.except != 0 {
			return true, false
		}
		terminal |= (read | write | except) & w.terminal
	}
	return terminal != 0, terminal != 0
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipQueuePoll(gp *g, interest ownershipInterest) {
	fd := interest.fd
	// Only checked entry points can produce these interests. Validate
	// the class before relying on its contribution to the vector bound.
	required := ownershipabi.WorkerEpoll
	if fd >= ownershipSelectBase {
		required = ownershipabi.WorkerMasks
	}
	if ownershipWorkerFeatures&required == 0 {
		ownershipFatal()
	}
	q := &ownershipHandoff.polls
	if interest.entry < 0 || fd == 0 || fd > ownershipSelectBase+ownershipFDSetSize || gp.schedlink != 0 || q.wait.tail == gp.guintptr() {
		ownershipFatal()
	}
	if t := interest.deadline; t != 0 && (q.deadline == 0 || t < q.deadline) {
		q.deadline = t
	}
	q.wait.pushBack(gp)
}

// Merge epoll instances, select masks and internal/poll interests.
// A probe consumes no event and never writes to a caller's buffer.
// Waiters on descriptor locks have no kernel entry.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipPollFiles(idle, mixed bool) {
	q := &ownershipHandoff.polls
	count := int(q.wait.size)
	// Each arrival has just missed its own nonblocking probe. It can
	// share the remaining turns, but may have advanced the deadline.
	// Always probe before sleeping. The scheduler still checks helper
	// completions on every turn, independently of descriptor readiness.
	if !idle && q.retry.left != 0 && q.retry.skip(ownershipNow(), q.deadline) {
		return
	}
	var previous uint32
	if q.packed == count {
		previous = q.retry.delay
	}
	q.retry = ownershipPollRetry{}
	fds, links, first := ownershipPollBuffer(count)
	used := 0
	// A queued G cannot change its interest. Linux ppoll leaves
	// fd and events intact and overwrites revents on success.
	start, link := 0, q.wait.head
	if q.packed >= first {
		start, link = q.packed, q.last.ptr().schedlink
		used = q.used
	} else {
		q.bits.active = 0
	}
	for i := start; i < count; i++ {
		gp := link.ptr()
		if gp == nil {
			ownershipFatal()
		}
		slot := ownershipPollSlot(gp)
		if slot.events == ownershipPollControl {
			link = gp.schedlink
			continue
		}
		if slot.fd >= ownershipSelectBase {
			used = ownershipPollGroup(&q.bits, ownershipPollMasks(gp), int(slot.fd-ownershipSelectBase), fds, links, used)
		} else {
			events := slot.events
			if events == 0 {
				events = ownershipPollRead
			}
			index := ownershipPollIndex(fds, links, used, int32(slot.fd-1), events)
			slot.entry = int32(index)
			if index == used {
				used++
			}
		}
		link = gp.schedlink
	}
	if link != 0 || start > count || used < 0 || used > count+ownershipFDSetSize {
		ownershipFatal()
	}
	q.packed, q.last, q.used = count, q.wait.tail, used

	// Sample the clock after packing, immediately before the wait.
	var tv timespec
	timeout := &tv
	if idle && !mixed {
		timeout = nil
		deadline := ownershipWaitDeadline()
		if deadline != 0 {
			timeout = &tv
			if t := ownershipNow(); t < deadline {
				tv.setNsec(int64(deadline - t))
			}
		}
	}
	n := ownershipSysPpoll(fds, used, timeout)
	batch := !idle && used > ownershipPollBatch && n == 0
	recheck := idle && mixed && used != 0 && ownershipPollWake.pid == 0
	var now uint64
	if q.deadline != 0 || batch || recheck {
		now = ownershipNow()
	}
	if n == 0 && (q.deadline == 0 || now < q.deadline) {
		if recheck {
			q.retry.idle(now, previous)
		} else if batch {
			q.retry.miss(used, now)
		}
		return
	}
	direct := n < 0
	projected := false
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
			var ready, handoff bool
			if slot.fd >= ownershipSelectBase {
				if n > 0 {
					if !projected {
						ownershipPollProject(&q.bits, fds, used, n)
						projected = true
					}
					ready, handoff = ownershipPollMatch(&q.bits, ownershipPollMasks(gp), int(slot.fd-ownershipSelectBase))
				}
			} else if slot.events != ownershipPollControl {
				if uint(slot.entry) >= uint(used) {
					ownershipFatal()
				}
				entry := (*ownershipPollFD)(add(unsafe.Pointer(fds), uintptr(slot.entry)*ownershipPollBytes))
				if entry.fd != int32(slot.fd-1) {
					ownershipFatal()
				}
				events := slot.events
				if events == 0 {
					events = ownershipPollRead
				}
				ready = entry.revents&(events|ownershipPollErrors) != 0
			}
			// Do not let a stale notification from another waiter
			// restart the timeout. Once the deadline has passed the
			// caller must leave the queue even on a busy descriptor.
			expired := slot.deadline != 0 && slot.deadline <= now
			if !expired && !ready {
				ownershipQueuePoll(gp, *slot)
				continue
			}
			if expired {
				*slot = ownershipInterest{entry: -1}
			} else if !handoff {
				*slot = ownershipInterest{}
			}
		} else if slot.events != 0 && n == -_EINTR {
			// A cancellable wait must retry through the descriptor state.
			*slot = ownershipInterest{}
		}
		ownershipReady(gp)
	}
}
