// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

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

//go:nosplit
//go:noinline
func ownershipDelay(ns int64) {
	if ns > 0 {
		ownershipWaitUntil(ownershipNow() + uint64(ns))
	}
}

// At most one sleep is outstanding per G. Use one cell per worker and
// one for main to store a binary min-heap of sleeping IDs, with the
// deadline in the sleeper's idle mailbox. No stack pointer escapes.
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
	if box.state != ownershipIdle || box.payload != nil || box.word == 0 || uint64(q.size) > ownershipHandoff.requested {
		ownershipFatal()
	}
	box.state = ownershipSleeping
	q.size++
	i := q.size
	cell := ownershipTimerCell(i)
	for i > 1 {
		parent := ownershipTimerCell(i / 2)
		_, p := ownershipTimerSlot(*parent)
		if p.word <= box.word {
			break
		}
		*cell = *parent
		i, cell = i/2, parent
	}
	*cell = id
}

// Restore the heap after detaching its earliest sleeper. MaxWorkerID
// leaves a bit for computing the child index without overflow.
//
//go:nosplit
//go:noinline
func ownershipPopTimer() {
	q := &ownershipHandoff.timers
	if q.size == 0 {
		ownershipFatal()
	}
	last := *ownershipTimerCell(q.size)
	q.size--
	if q.size == 0 {
		q.root = 0
		return
	}
	_, tail := ownershipTimerSlot(last)
	cell := &q.root
	for child := uint32(2); child <= q.size; child *= 2 {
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
		*cell = *next
		cell = next
	}
	*cell = last
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSleep(ns int64) bool {
	if ns <= 0 {
		return false
	}
	deadline := ownershipNow() + uint64(ns)
	// The timer heap belongs to the scheduler M. Finish a parallel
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
	box.word = deadline
	ownershipSetTimer(id, box)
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
		if box.state != ownershipSleeping || box.payload != nil {
			ownershipFatal()
		}
		if box.word > now {
			break
		}
		ownershipPopTimer()
		box.state = ownershipMatched
		ownershipReady(gp)
	}
	if idle && first.state != ownershipMatched {
		ownershipFatal()
	}
}
