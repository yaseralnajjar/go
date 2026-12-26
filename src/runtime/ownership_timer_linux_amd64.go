// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// Signal links are one-based indices into the fixed channel table. The
// controller installs an edge before publishing the child. An earlier
// slot can only parent a later one, so no edge can introduce a cycle.
type ownershipSignal struct {
	first, next uint32
	// Before close, the outcome to publish on expiry. After close,
	// the immutable winning outcome, including inherited causes.
	outcome  int
	closedAt uint64 // one monotonic instant for the entire cancellation tree
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSignalLink(parent, child unsafe.Pointer) {
	p, from := ownershipLookupChannel(parent)
	c, to := ownershipLookupChannel(child)
	if p >= c || from.state.capacity != 0 || from.state.elemBytes != 0 || to.state.capacity != 0 || to.state.elemBytes != 0 ||
		to.state.linked || to.state.closed || to.signal.first != 0 {
		ownershipFatal()
	}
	to.state.linked = true
	if from.state.closed {
		if !ownershipTimerClaim(child, from.signal.outcome) {
			ownershipFatal()
		}
		return
	}
	to.signal.next = from.signal.first
	from.signal.first = c + 1
}

// The scheduler P serializes a timer and its controller. Only the
// winning close can record a cause. Each detached sibling list doubles
// as work space for the walk, without recursion or allocation. Leave
// the root's own sibling link intact when a child wins independently.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipTimerClaim(signal unsafe.Pointer, outcome int) bool {
	_, slot := ownershipLookupChannel(signal)
	if slot.state.capacity != 0 || slot.state.elemBytes != 0 {
		ownershipFatal()
	}
	if slot.state.closed {
		return false
	}
	now := ownershipNow()
	var pending uint32
	for {
		if !slot.state.closed {
			slot.signal.closedAt = now
			slot.signal.outcome = outcome
			ownershipClose(unsafe.Pointer(slot), false)
			for i := slot.signal.first; i != 0; {
				child := ownershipChannelAt(i - 1)
				i, child.signal.next, pending = child.signal.next, pending, i
			}
			slot.signal.first = 0
		}
		if pending == 0 {
			return true
		}
		slot = ownershipChannelAt(pending - 1)
		pending, slot.signal.next = slot.signal.next, 0
	}
}

// A stopped callback must leave the timer heap promptly, even for a
// deadline years away. Use the same queue withdrawal as a timed select.
// Expiry only makes the worker runnable. Stop can still win before the
// worker claims the callback, but never after it enters user code.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipTimerWait(signal unsafe.Pointer, deadline uint64) bool {
	_, slot := ownershipLookupChannel(signal)
	if slot.state.capacity != 0 || slot.state.elemBytes != 0 || deadline == ownershipTimerOff && !slot.state.linked {
		ownershipFatal()
	}
	// An inherited deadline already has a waiter on an ancestor.
	if slot.state.closed || deadline == ownershipTimerOff {
		return false
	}
	if deadline != 0 {
		ownershipRegister(signal, 0, false, 0, nil)
		ownershipRegister(nil, 1, false, deadline, nil)
		winner, cancelled := ownershipAwait()
		if cancelled {
			return false
		}
		if winner == 0 {
			// Complete the selected receive before leaving the worker.
			if _, _, ok := ownershipReceive(signal); ok {
				ownershipFatal()
			}
			return false
		}
		if winner != 1 {
			ownershipFatal()
		}
	}
	return ownershipTimerClaim(signal, slot.signal.outcome)
}

// Register an absolute deadline for a new cancellation signal. Unlike a
// timer callback, a deadline in the past must cancel before the caller
// regains control. A later worker observes the closed gate and exits.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSignalDeadline(gate unsafe.Pointer, tick uint64, inherited bool, expiry int) uint64 {
	now := ownershipNow()
	_, slot := ownershipLookupChannel(gate)
	if slot.state.closed {
		return 0
	}
	if inherited {
		return ownershipTimerOff
	}
	slot.signal.outcome = expiry
	if tick > now {
		return tick
	}
	if !ownershipTimerClaim(gate, expiry) {
		ownershipFatal()
	}
	return 0
}

// Reading the state also joins any active parallel batch. A closed
// signal is immutable. Keep these values in sync with the compiler.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSignalCause(signal unsafe.Pointer) int {
	_, slot := ownershipLookupChannel(signal)
	if slot.state.capacity != 0 || slot.state.elemBytes != 0 {
		ownershipFatal()
	}
	if !slot.state.closed {
		return 0
	}
	return slot.signal.outcome
}

// A worker can derive a private timeout from a shared signal without
// linking its frame into the channel table. A manual cancellation can
// only commit while both sources are pending. Otherwise compare the
// parent's close instant with the child's deadline, even if the worker
// was parked elsewhere until both events had happened.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipChildCause(signal unsafe.Pointer, deadline uint64, outcome int) int {
	_, slot := ownershipLookupChannel(signal)
	if slot.state.capacity != 0 || slot.state.elemBytes != 0 {
		ownershipFatal()
	}
	if outcome&3 == 1 {
		return outcome
	}
	if slot.state.closed && slot.signal.closedAt < deadline {
		return slot.signal.outcome
	}
	if deadline <= ownershipNow() {
		return outcome
	}
	return 0
}

// Read the two clocks in the same order as time.now on Linux.
// A wall second may be negative. Check the nanosecond field for
// failure before publishing either part of the reading.
func ownershipWall() (sec, nsec int64)

//go:nosplit
//go:noinline
func ownershipReadTime() (int64, int64, int64) {
	sec, nsec := ownershipWall()
	if uint64(nsec) >= 1e9 {
		ownershipFatal()
	}
	return sec, nsec, int64(ownershipNow())
}

// Use CLOCK_MONOTONIC for both the timestamp and the absolute sleep.
// An interrupted syscall retries the same deadline. The current
// positive int64 time plus a positive Duration fits in a uint64.
func ownershipClock() int64
func ownershipClockSleep(sec, nsec int64) int64

//go:nosplit
//go:noinline
func ownershipNow() uint64 {
	t := ownershipClock()
	if t < 0 {
		ownershipFatal()
	}
	return uint64(t)
}

//go:nosplit
//go:noinline
func ownershipWaitUntil(deadline uint64) {
	const second = 1000000000
	sec, nsec := int64(deadline/second), int64(deadline%second)
	for {
		switch ownershipClockSleep(sec, nsec) {
		case 0:
			return
		case -4: // EINTR
			continue
		default:
			ownershipFatal()
		}
	}
}

// A deadline is the sum of two nonnegative int64 values. Reserve
// the one larger value for timers with no pending delivery.
const ownershipTimerOff = ^uint64(0)

//go:nosplit
//go:noinline
func ownershipDelay(ns int64, deadline uint64) {
	if ns <= 0 && deadline == 0 {
		return
	}
	if deadline == ownershipTimerOff {
		// With no scheduler there is no other source of progress.
		ownershipFatal()
	}
	start := ownershipNow()
	if deadline == 0 {
		deadline = start + uint64(ns)
	}
	if deadline > start {
		ownershipWaitUntil(deadline)
	}
}

// Evaluate a timer operand once, before the remaining select operands.
// A nonpositive duration is ready at the next probe.
//
//go:nosplit
//go:noinline
func ownershipDeadline(ns int64) uint64 {
	return ownershipNow() + uint64(max(ns, 0))
}

// A private context can be observed only by its current goroutine.
// The compiler records a manual cancellation only while the deadline
// is still pending. Once either outcome wins it cannot be overwritten.
// The low two bits encode Err (1 for manual, 2 for timeout). The
// remaining bits identify Cause. See ownership.contextOutcomeBits.
//
//go:nosplit
//go:noinline
func ownershipLocalCause(deadline uint64, outcome int) int {
	if outcome&3 == 1 || ownershipNow() >= deadline {
		return outcome
	}
	return 0
}

// At most one timer is outstanding per G. Use one cell per worker and
// one for main to store a binary min-heap of sleeping IDs, with the
// deadline in the sleeper's idle mailbox. While parked in this heap the
// mailbox has no channel, so its channel field holds the heap position.
// A channel match can then withdraw a competing deadline in O(log n).
// No stack pointer escapes.
// Heap positions and IDs are both one-based. Position 1 is the root,
// ID 1 is main, and worker IDs start at 2. A cell need not hold its
// own worker's ID. The scheduler retains all cells until the last
// worker retires, when at most main can remain in the heap.
type ownershipTimers struct {
	root, size uint32
}

//go:nosplit
//go:noinline
func ownershipTimerSlot(id uint32) (*g, *ownershipMailbox) {
	if id == 1 {
		return &ownershipMainG, &ownershipHandoff.main
	}
	if id < 2 {
		ownershipFatal()
	}
	w := ownershipWorkerAt(uint64(id - 2))
	if w.g.goid != uint64(id-1) {
		ownershipFatal()
	}
	return &w.g, &w.box
}

//go:nosplit
//go:noinline
func ownershipTimerCell(i uint32) *uint32 {
	if i == 1 {
		return &ownershipHandoff.timers.root
	}
	return &ownershipWorkerAt(uint64(i) - 2).timer
}

//go:nosplit
//go:noinline
func ownershipSetTimer(id uint32, box *ownershipMailbox) {
	q := &ownershipHandoff.timers
	if box.state != ownershipIdle || box.payload != nil || box.word == 0 || uint64(q.size) > ownershipHandoff.slots {
		ownershipFatal()
	}
	box.state = ownershipSleeping
	q.size++
	ownershipTimerUp(q.size, id, box)
}

//go:nosplit
//go:noinline
func ownershipTimerUp(i, id uint32, box *ownershipMailbox) {
	cell := ownershipTimerCell(i)
	for i > 1 {
		parent := ownershipTimerCell(i / 2)
		_, p := ownershipTimerSlot(*parent)
		if p.word <= box.word {
			break
		}
		*cell, p.channel = *parent, i
		i, cell = i/2, parent
	}
	*cell, box.channel = id, i
}

// Move the tail into the vacated position. A channel can win against
// any timer, so the replacement may have to move in either direction.
//
//go:nosplit
//go:noinline
func ownershipPopTimer(box *ownershipMailbox) {
	q := &ownershipHandoff.timers
	i := box.channel
	if i == 0 || i > q.size {
		ownershipFatal()
	}
	cell := ownershipTimerCell(i)
	_, current := ownershipTimerSlot(*cell)
	if current != box {
		ownershipFatal()
	}
	box.channel = 0
	last := *ownershipTimerCell(q.size)
	q.size--
	if i > q.size {
		*cell = 0
		return
	}
	_, tail := ownershipTimerSlot(last)
	if tail.word < box.word {
		ownershipTimerUp(i, last, tail)
		return
	}
	// MaxWorkerID leaves a bit for computing the child index.
	for child := 2 * i; child <= q.size; child *= 2 {
		next := ownershipTimerCell(child)
		_, first := ownershipTimerSlot(*next)
		if child < q.size {
			right := ownershipTimerCell(child + 1)
			_, second := ownershipTimerSlot(*right)
			if second.word < first.word {
				child++
				next, first = right, second
			}
		}
		if tail.word <= first.word {
			break
		}
		*cell, first.channel = *next, i
		cell, i = next, child
	}
	*cell, tail.channel = last, i
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSleep(ns int64, deadline uint64) bool {
	if ns <= 0 && deadline == 0 {
		return false
	}
	start := ownershipNow()
	if deadline == 0 {
		deadline = start + uint64(ns)
	}
	if deadline <= start {
		return false
	}
	// The timer heap belongs to the P. Finish a parallel
	// batch before accessing it, even on the primary M.
	if ownershipBatchActive {
		ownershipPark(_Grunnable)
		if ownershipBatchActive || ownershipOnHelper() {
			ownershipFatal()
		}
	}
	gp := getg()
	id := uint32(1)
	if gp != &ownershipMainG {
		id = uint32(gp.goid) + 1
	}
	g, box := ownershipTimerSlot(id)
	if gp != g {
		ownershipFatal()
	}
	// A stopped or drained private timer can only resume on
	// shutdown. It must not keep the scheduler's heap alive.
	if deadline == ownershipTimerOff {
		if box.state != ownershipIdle || box.payload != nil {
			ownershipFatal()
		}
		box.state = ownershipSleeping
	} else {
		box.word = deadline
		ownershipSetTimer(id, box)
	}
	ownershipPark(_Grunnable)
	if box.state == ownershipCancelled {
		return true
	}
	if box.state != ownershipMatched {
		ownershipFatal()
	}
	box.ownershipWait = ownershipWait{}
	return false
}

// Only block the scheduler after all runnable work has drained. Check
// for due timers between batches too, so a busy channel cannot starve
// a sleeper. Detach each timer before publishing the goroutine.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWakeTimers(idle bool) {
	q := &ownershipHandoff.timers
	_, first := ownershipTimerSlot(q.root)
	if idle {
		ownershipWaitUntil(first.word)
	}
	now := ownershipNow()
	for q.root != 0 {
		gp, box := ownershipTimerSlot(q.root)
		if box.state != ownershipSleeping && box.state != ownershipSelecting || box.payload != nil {
			ownershipFatal()
		}
		if box.word > now {
			break
		}
		id := q.root
		ownershipPopTimer(box)
		if box.state == ownershipSelecting {
			s := &ownershipHandoff.mainSelect
			selector := uint32(ownershipMainSelector)
			if id != 1 {
				selector = id - 1
				s = ownershipWorkerAt(uint64(id) - 2).selection
			}
			if s == nil || !s.queued || s.timed == 0 {
				ownershipFatal()
			}
			// Withdraw every offer before publishing the winning arm.
			ownershipUnselect(selector, s)
			s.clearOffers()
			s.winner = ownershipChoose(s.timed)
		}
		box.state = ownershipMatched
		ownershipReady(gp)
	}
	if idle && first.state != ownershipMatched {
		ownershipFatal()
	}
}
