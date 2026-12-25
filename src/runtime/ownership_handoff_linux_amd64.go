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

// One exchange can be outstanding per G. In particular a second send must
// not overwrite a value matched to a receiver that has yet to resume.
type ownershipWait struct {
	word     uint64
	channel  uint32 // index of the queue holding this waiter
	state    uint8
	stopping bool // complete a selected pointer transfer before shutdown
	closed   bool // a blocked receiver was woken without a value
}

const (
	ownershipIdle = iota
	ownershipSending
	ownershipReceiving
	ownershipMatched
	ownershipCancelled
	ownershipSelecting
	ownershipSelectedSend
	ownershipSelectedRecv
	ownershipSleeping
	ownershipJoining   // a root waiting for its last descendant
	ownershipComputing // queued independently, with no channel operation in flight
	ownershipYielding  // runnable at a loop boundary on the scheduler thread
	ownershipInFile    // in a descriptor call until the scheduler resumes the caller
)

// A non-nil payload is an allocator object owned by this mailbox.
// Scalar exchanges only access the embedded wait record.
type ownershipMailbox struct {
	ownershipWait
	payload *notInHeap
}

const (
	ownershipQueueLimit = ownershipabi.InlineWorkers + 1
	ownershipWorkerMask = ownershipabi.InlineWorkers - 1
	ownershipBufferMask = ownershipabi.InlineBuffered - 1
)

// Each G has one mailbox because it can have only one pending operation.
// Buffers and native wait queues are independent for each shared channel.
type ownershipScheduler struct {
	main ownershipMailbox

	// Track cumulative launches separately from the directory high-water mark.
	// A worker is on at most one list, and on neither after publication.
	requested   uint64
	slots       uint64
	free        uint32 // stack of retired worker IDs
	first, last uint32 // pending launches in source order
	lastEntry   int    // most recent main launch in this group
	lastSpawn   int    // most recent launch, including grouped siblings

	inline      [ownershipabi.InlineChannels]ownershipInlineQueue
	selectState uint64 // accessed only while holding the P
	selectors   ownershipSelectorQueue
	mainSelect  ownershipSelection
	timers      ownershipTimers
	files       ownershipFilePool
	polls       ownershipPollSet
}

type ownershipChannel struct {
	initialized, closed   bool
	expired               bool   // a deadline won the race to close a cancellation signal
	linked                bool   // has a cancellation parent
	busy                  uint32 // excludes concurrent buffer transfers within a batch
	capacity, head, count uintptr
	elemBytes             uintptr // zero for a scalar channel
	selectArms            uint64  // registered cases, immutable during a parallel batch
	inline                *ownershipInlineQueue
	ring                  *notInHeap // owns all slots if inline storage is unavailable
}

var ownershipHandoff ownershipScheduler

// Only the scheduler changes this flag. Publish it before submitting
// work or offering processors to descriptor helpers. Clear it after
// the last acknowledgment or return of the last borrowed processor.
var ownershipBatchActive bool

// One M at a time owns this P and its local run queue. No syscall,
// preemption, background runtime worker or work stealer can publish to it.
var ownershipP p

func ownershipStartMain()
func ownershipStartWorker(gp *g)
func ownershipDispatch(gp *g)
func ownershipPark(status uint32)

// The assembly loop issues synchronous writes and retains no pointer.
//
//go:noescape
func ownershipWrite(s string)

// Main brackets each checked loop. On an exceptional exit the
// scheduler drains outstanding workers before closing the pool on g0.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipCycleStacks(active bool) {
	idle := &ownershipIdleStacks
	if getg() != &ownershipMainG && (active || getg() != getg().m.g0) || idle.active == active {
		ownershipFatal()
	}
	idle.active = active
	if !active {
		for idle.n != 0 {
			idle.n--
			i := idle.n % uint(len(idle.stack))
			lo := uintptr(unsafe.Pointer(idle.stack[i]))
			idle.stack[i] = nil
			ownershipUnmap(lo-ownershipabi.StackSize, 2*ownershipabi.StackSize)
		}
	}
}

//go:nosplit
//go:noinline
func ownershipSharedChan(index, count, capacity, elemBytes uintptr) unsafe.Pointer {
	main := getg() == &ownershipMainG
	if main {
		if ownershipChannels.base == nil {
			ownershipReserveChannels(count)
		}
		if count != ownershipChannels.count {
			ownershipFatal()
		}
	} else if count != 0 || capacity != 0 || elemBytes != 0 {
		ownershipFatal()
	}
	if index >= ownershipChannels.count {
		ownershipFatal()
	}
	h := &ownershipChannelAt(uint32(index)).state
	if main {
		var inline *ownershipInlineQueue
		if index < ownershipabi.InlineChannels {
			inline = &ownershipHandoff.inline[index&(ownershipabi.InlineChannels-1)]
		}
		ownershipBufferInit(h, capacity, elemBytes, inline)
	} else if !h.initialized {
		ownershipFatal()
	}
	return unsafe.Pointer(h)
}

// Verify membership and alignment before accessing the channel. A worker
// can only receive handles reconstructed from a checked launch site.
//
//go:nosplit
//go:noinline
func ownershipLookupChannel(channel unsafe.Pointer) (uint32, *ownershipChannelSlot) {
	// Wait queues, selectors and close still belong to the scheduler.
	// Even the primary G must yield until all concurrent transfers
	// have finished. It resumes here before any pending worker runs.
	if ownershipBatchActive {
		ownershipPark(_Grunnable)
		if ownershipBatchActive || ownershipOnHelper() {
			ownershipFatal()
		}
	}
	index, slot := ownershipFindChannel(channel)
	if slot == nil {
		ownershipFatal()
	}
	return index, slot
}

//go:nosplit
//go:noinline
func ownershipChanReady(channel unsafe.Pointer, sending bool) bool {
	i, slot := ownershipLookupChannel(channel)
	h, q := &slot.state, &slot.native.channel
	if sending {
		if h.count < h.capacity || q.recvq.first != nil {
			return true
		}
	} else if h.closed || h.count != 0 || q.sendq.first != nil {
		return true
	}
	peer, _ := ownershipSelectPeer(i, sending, false)
	return peer != nil
}

// ownershipChoose returns the ordinal of a ready case, or -1 for
// default. Each case has its own bit, including duplicate channels.
// The first readiness probe already gave this G exclusive use of the P.
// No other G can change the queues until the selected exchange.
//
//go:nosplit
//go:noinline
func ownershipChoose(ready uint64) int {
	if ready == 0 {
		return -1
	}
	n := uint64(0)
	for bits := ready; bits != 0; bits &= bits - 1 {
		n++
	}
	var rank uint64
	if n > 1 {
		// Sample a rank with xorshift64*. Reject the unused tail of
		// the smallest power of two covering n to avoid modulo bias.
		mask := uint64(1)
		for mask < n-1 {
			mask = mask<<1 | 1
		}
		for {
			x := ownershipHandoff.selectState
			x ^= x >> 12
			x ^= x << 25
			x ^= x >> 27
			ownershipHandoff.selectState = x
			rank = (x * 2685821657736338717 >> 32) & mask
			if rank < n {
				break
			}
		}
	}
	for i := 0; ; i++ {
		if ready&1 != 0 {
			if rank == 0 {
				return i
			}
			rank--
		}
		ready >>= 1
	}
}

//go:nosplit
//go:noinline
func ownershipChanInfo(channel unsafe.Pointer, capacity bool) int {
	if ownershipBatchActive {
		_, slot := ownershipFindChannel(channel)
		if slot == nil {
			ownershipFatal()
		}
		// Capacity is fixed before publication. Only a concurrent
		// buffered transfer can change the count during this batch.
		if capacity {
			return int(slot.state.capacity)
		}
		if n, ok := ownershipTryCount(&slot.state); ok {
			return n
		}
	}
	_, slot := ownershipLookupChannel(channel)
	h := &slot.state
	if capacity {
		return int(h.capacity)
	}
	return int(h.count)
}

//go:nosplit
//go:noinline
func ownershipWorkerID() int {
	id := getg().goid
	if id == 0 || id > ownershipabi.MaxWorkerID {
		ownershipFatal()
	}
	return ownershipWorkerAt(id - 1).entry
}

//go:nosplit
//go:noinline
func ownershipSpawn(compute bool, entry, mask int) {
	h := &ownershipHandoff
	first := h.requested == 0
	if entry < 1 || mask <= 0 || mask != 1 && (compute || entry > ownershipabi.MaxWorkerID) {
		ownershipFatal()
	}
	// Child launches may interleave with main and may arrive in any
	// order. Only main initializes capture slots, in increasing order.
	main := getg() == &ownershipMainG
	if entry <= ownershipabi.MaxWorkerID {
		if !main || !first && entry <= h.lastEntry {
			ownershipFatal()
		}
		h.lastEntry = entry
	} else {
		record := entry % ownershipabi.ChildOffset
		if first || compute || entry > ownershipabi.MaxWorkerEntry || record < 1 || record > h.lastEntry {
			ownershipFatal()
		}
		// A group opened by main is contiguous. Each following
		// sibling advances its ordinal and reuses the same record.
		// Child launches from workers can arrive in any order.
		if main && (record != h.lastEntry || h.lastSpawn != entry-ownershipabi.ChildOffset) {
			ownershipFatal()
		}
	}
	// A main launch can select a nonempty subset of a group of
	// leaf workers. Iterate in source order. Skipped edges have no
	// worker slot, but still occupy an ordinal in the adapter.
	// A single launch (including every child) uses mask 1.
	for {
		if mask&1 != 0 {
			id := h.free
			if id == 0 {
				if h.slots >= ownershipabi.MaxWorkerID {
					ownershipFatal()
				}
				if h.slots >= ownershipabi.InlineWorkers && h.slots&(h.slots-1) == 0 {
					ownershipGrowWorkers(h.slots)
				}
				h.slots++
				id = uint32(h.slots)
			}
			w := ownershipWorkerAt(uint64(id) - 1)
			if w.goid != 0 || w.argc != 0 || w.extra != nil || w.treeRoot != 0 || w.descendants != 0 {
				ownershipFatal()
			}
			if h.free != 0 {
				h.free = w.nextSlot
			}
			w.entry, w.compute, w.lastChild = entry, compute, 0
			w.recurring = false
			w.nextSlot = 0
			if h.last == 0 {
				h.first = id
			} else {
				ownershipWorkerAt(uint64(h.last) - 1).nextSlot = id
			}
			h.last, h.lastSpawn = id, entry
			ownershipHandoff.requested++
		}
		mask >>= 1
		if mask == 0 {
			return
		}
		entry += ownershipabi.ChildOffset
	}
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchange(channel unsafe.Pointer, value uint64, sending bool) (uint64, bool) {
	if getg() != &ownershipMainG {
		ownershipFatal()
	}
	word, cancelled, _ := ownershipExchangeCore(ownershipCaller(channel, false), value, sending)
	return word, cancelled
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWorkerExchange(channel unsafe.Pointer, value uint64, sending bool) (uint64, bool) {
	worker := ownershipWorkerAt(getg().goid - 1)
	if getg() != &worker.g {
		ownershipFatal()
	}
	if ownershipBatchActive {
		if word, _, ok := ownershipTryBuffer(channel, value, nil, sending, false); ok {
			return word, false
		}
	}
	word, cancelled, _ := ownershipExchangeCore(ownershipCaller(channel, false), value, sending)
	return word, cancelled
}

//go:nosplit
//go:noinline
func ownershipCaller(channel unsafe.Pointer, pointer bool) *ownershipMailbox {
	index, ch := ownershipLookupChannel(channel)
	h := &ownershipHandoff
	if pointer != (ch.state.elemBytes != 0) {
		ownershipFatal()
	}
	own := &h.main
	if gp := getg(); gp != &ownershipMainG {
		worker := ownershipWorkerAt(gp.goid - 1)
		if gp != &worker.g {
			ownershipFatal()
		}
		own = &worker.box
	}
	if (own.state == ownershipSelectedSend || own.state == ownershipSelectedRecv) && own.channel != index {
		ownershipFatal()
	}
	own.channel = index
	return own
}

// The checked sender has exclusive close rights. All queued receivers
// are waiting on an empty channel. Preserve matched values and let later
// receives drain any buffered messages before observing the closed state.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipClose(channel unsafe.Pointer, pointer bool) {
	own := ownershipCaller(channel, pointer)
	i := own.channel
	slot := ownershipChannelAt(i)
	h, q := &slot.state, &slot.native.channel
	if h.closed || own.state != ownershipIdle || q.sendq.first != nil || q.recvq.first != nil && h.count != 0 {
		ownershipFatal()
	}
	h.closed = true
	for {
		if q.recvq.first == nil {
			if peer, _ := ownershipSelectPeer(i, true, false); peer == nil {
				break
			}
		}
		peer, gp := ownershipWaitMatch(getg(), own, true)
		if gp == nil || peer == nil {
			ownershipFatal()
		}
		peer.word, peer.closed, peer.state = 0, true, ownershipMatched
		ownershipReady(gp)
	}
	if h.ring != nil && h.count == 0 {
		ownershipRetireRing(h)
	}
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipReceive(channel unsafe.Pointer) (uint64, bool, bool) {
	if ownershipBatchActive {
		if word, _, ok := ownershipTryBuffer(channel, 0, nil, false, false); ok {
			return word, false, true
		}
	}
	return ownershipExchangeCore(ownershipCaller(channel, false), 0, false)
}

// Return the value, cancellation status and receive success separately.
// A matched receive remains successful even if close precedes resumption.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangeCore(own *ownershipMailbox, value uint64, sending bool) (uint64, bool, bool) {
	h := &ownershipChannelAt(own.channel).state
	if own.state == ownershipSelectedSend || own.state == ownershipSelectedRecv {
		if sending != (own.state == ownershipSelectedSend) {
			ownershipFatal()
		}
		result, ok := own.word, !sending && !own.closed
		own.ownershipWait = ownershipWait{}
		return result, false, ok
	}
	if own.state != ownershipIdle || sending && h.closed {
		ownershipFatal()
	}
	if h.closed && h.count == 0 {
		return 0, false, false
	}
	if peer, gp := ownershipWaitMatch(getg(), own, sending); peer != nil {
		if sending {
			peer.word = value
			value = 0
		} else {
			value = peer.word
		}
		if gp != nil {
			peer.state = ownershipMatched
			ownershipReady(gp)
		} else if h.closed && h.count == 0 && h.ring != nil {
			ownershipRetireRing(h)
		}
		return value, false, !sending
	}
	own.state = ownershipReceiving
	if sending {
		own.state, own.word = ownershipSending, value
	}
	ownershipPark(_Grunnable)
	if own.state == ownershipCancelled {
		return 0, true, false
	}
	if own.state != ownershipMatched {
		ownershipFatal()
	}
	result, ok := own.word, !sending && !own.closed
	own.ownershipWait = ownershipWait{}
	return result, false, ok
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangePointer(channel unsafe.Pointer, value *notInHeap, sending bool) (*notInHeap, bool) {
	if getg() != &ownershipMainG {
		ownershipFatal()
	}
	return ownershipExchangePointerCore(ownershipCaller(channel, true), value, sending, false)
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWorkerExchangePointer(channel unsafe.Pointer, value *notInHeap, sending bool) (*notInHeap, bool) {
	worker := ownershipWorkerAt(getg().goid - 1)
	if getg() != &worker.g {
		ownershipFatal()
	}
	if ownershipBatchActive {
		if _, ptr, ok := ownershipTryBuffer(channel, 0, value, sending, true); ok {
			return ptr, false
		}
	}
	return ownershipExchangePointerCore(ownershipCaller(channel, true), value, sending, false)
}

// A range or a guarded comma-ok receive can observe a closed pointer
// channel. A nil payload never introduces a live owner.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipDrainPointer(channel unsafe.Pointer) (*notInHeap, bool) {
	if ownershipBatchActive {
		if _, ptr, ok := ownershipTryBuffer(channel, 0, nil, false, true); ok {
			return ptr, false
		}
	}
	return ownershipExchangePointerCore(ownershipCaller(channel, true), nil, false, true)
}

// Transfer each payload by taking and clearing the same slot. A matched
// sender can still be suspended while its receiver has already freed or
// forwarded the object. Its mailbox must then hold nil.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangePointerCore(own *ownershipMailbox, value *notInHeap, sending, draining bool) (*notInHeap, bool) {
	h := &ownershipChannelAt(own.channel).state
	if draining && (sending || own.state != ownershipIdle && own.state != ownershipSelectedRecv) || sending && h.closed {
		ownershipFatal()
	}
	if own.state == ownershipSelectedSend || own.state == ownershipSelectedRecv {
		// The match removed all other offers. A selected sender has
		// already lost the object, even if the receiver has freed it.
		result, cancelled := own.payload, own.stopping
		if sending != (own.state == ownershipSelectedSend) || own.closed && (!draining || !h.closed) ||
			(sending || own.closed) != (result == nil) {
			ownershipFatal()
		}
		own.payload = nil
		own.ownershipWait = ownershipWait{}
		if cancelled {
			own.state = ownershipCancelled
		}
		return result, cancelled
	}
	if own.state != ownershipIdle || own.payload != nil || sending != (value != nil) {
		ownershipFatal()
	}
	if h.closed && h.count == 0 {
		if !draining {
			ownershipFatal()
		}
		return nil, false
	}
	if peer, gp := ownershipWaitMatch(getg(), own, sending); peer != nil {
		result := peer.payload
		if sending != (result == nil) {
			ownershipFatal()
		}
		// A parked sender gives up its payload. A parked receiver acquires
		// the supplied one. Publish the match only after that move.
		peer.payload = value
		if gp != nil {
			peer.state = ownershipMatched
			ownershipReady(gp)
		} else if h.closed && h.count == 0 && h.ring != nil {
			ownershipRetireRing(h)
		}
		return result, false
	}
	own.state = ownershipReceiving
	if sending {
		own.payload, own.state = value, ownershipSending
	}
	ownershipPark(_Grunnable)
	result := own.payload
	own.payload = nil
	if own.state == ownershipCancelled {
		return result, true
	}
	if own.state != ownershipMatched || own.closed && !draining || (sending || own.closed) != (result == nil) {
		ownershipFatal()
	}
	own.ownershipWait = ownershipWait{}
	return result, false
}

// Use the atomic primitives directly. Their amd64 operations do not
// depend on inline bodies exported by a separately built atomic package.
func ownershipStatus(gp *g) *uint32 { return (*uint32)(unsafe.Pointer(&gp.atomicstatus)) }

// The waiter cannot be running: g0 marked it waiting after saving the
// continuation. Publish on this thread before the matching exchange returns.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipReady(gp *g) {
	if gp == nil || gp == getg() || gp.m != nil || gp.sched.sp == 0 || gp.sched.pc == 0 ||
		atomic.Load(ownershipStatus(gp)) != _Gwaiting {
		ownershipFatal()
	}
	atomic.Store(ownershipStatus(gp), _Grunnable)
	ownershipPublish(gp)
}

// Keep the oldest runnable goroutines in the native P ring. Each
// additional ready G contributes its own link to the FIFO suffix.
// Only the scheduler M publishes or consumes this queue.
var ownershipOverflow gQueue

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipPublish(gp *g) {
	// A newly runnable peer gets a turn at the next poll, even if
	// the operation that woke it did not itself block.
	ownershipPollBudget = 0
	head, tail := ownershipP.runqhead, ownershipP.runqtail
	if gp == nil || gp.schedlink != 0 || atomic.Load(ownershipStatus(gp)) != _Grunnable ||
		tail-head > ownershipQueueLimit || ownershipP.runnext != 0 {
		ownershipFatal()
	}
	if tail-head == ownershipQueueLimit {
		q := &ownershipOverflow
		if q.size < 0 || q.size >= ownershipabi.MaxWorkerID || q.tail == gp.guintptr() {
			ownershipFatal()
		}
		q.pushBack(gp)
		return
	}
	u := gp.guintptr()
	q := gQueue{head: u, tail: u, size: 1}
	runqputbatch(&ownershipP, &q)
	if q.size != 0 || q.head != 0 || q.tail != 0 || ownershipP.runqhead != head || ownershipP.runqtail != tail+1 ||
		ownershipP.runq[tail%uint32(len(ownershipP.runq))] != u {
		ownershipFatal()
	}
}

// ownershipTake calls the audited upstream entry directly, including in
// builds where the compiler would inline it into a Go caller.
func ownershipTake() *g

// Refill a vacated ring position before the caller can publish another
// goroutine. The overflow queue cannot be nonempty with an empty ring.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipNext() *g {
	gp := ownershipTake()
	q := &ownershipOverflow
	if q.head != 0 {
		next := q.pop()
		if gp == nil || gp == next || q.size < 0 || (q.size == 0) != (q.head == 0) || (q.head == 0) != (q.tail == 0) {
			ownershipFatal()
		}
		next.schedlink = 0
		ownershipPublish(next)
	} else if q.size != 0 || q.tail != 0 {
		ownershipFatal()
	}
	return gp
}

//go:nosplit
//go:nowritebarrierrec
func ownershipSchedule(envp **byte) bool {
	helpers := ownershipComputeLimit(envp)
	h := &ownershipHandoff
	h.files.limit = uint32(helpers + 1)
	var launched, retired uint64
	var mainDelay uint16
	var deadlocked, overlap bool
	// Each dispatched G stays in its helper slot until the scheduler
	// takes it back in FIFO order. At most one dequeued G was not
	// submitted. Process it after all successful submissions.
	var pending *ownershipThread
	var retry *g
	// Returned workers are detached from their helpers. Drain all
	// their parks before main or another worker can use the queues.
	var parks guintptr
	ownershipPrimary.set(getg().m)
	if ownershipWorkerFeatures&(ownershipabi.WorkerMasks|ownershipabi.WorkerEpoll) != 0 {
		ownershipInitPollWake()
	}
	for i := 1; i < len(ownershipAux); i++ {
		ownershipAux[i-1].more = &ownershipAux[i]
		ownershipAux[i].shared = true
	}
	ownershipFileState = ownershipFileScheduled
	ownershipStartMain()
	ownershipPublish(&ownershipMainG)
	for {
		var gp *g
		completed := false
		queued := pending != nil || retry != nil || parks != 0
		if !queued {
			gp = ownershipNext()
			if h.polls.wait.head != 0 {
				mixed := ownershipFileState != ownershipFileScheduled || h.files.active != 0
				ownershipPollFiles(gp == nil, mixed)
				if gp == nil {
					gp = ownershipNext()
				}
			}
			// Drain completed calls before deciding whether main needs a
			// helper. A pending call on main is itself runnable work and
			// may be needed to unblock a worker, so never wait for it.
			if ownershipFileState == ownershipFileActive || h.files.active != 0 {
				idle := gp == nil && ownershipFileState != ownershipFileWaiting
				// Only a worker returning from a descriptor call may
				// precede a staged submission. Run main, start a compute
				// batch or block only after submitting every pending call.
				continuation := h.files.staged != nil && gp != nil && gp != &ownershipMainG && ownershipFileState != ownershipFileWaiting &&
					ownershipWorkerAt(gp.goid-1).box.state == ownershipInFile
				// Only worker calls may borrow. When at most one can
				// do so, preserve exclusive access to the P and its poll
				// allowance. Otherwise every borrower is a batch worker.
				ownershipBatchActive = idle && helpers != 0 && h.files.active > 1
				mainReady, returned := ownershipFileReady(idle, continuation)
				ownershipBatchActive = false
				if returned != nil {
					if gp != nil || ownershipFileState == ownershipFileWaiting {
						ownershipFatal()
					}
					gp, completed = returned, true
				}
				if mainReady {
					if ownershipMainG.m != nil || atomic.Load(ownershipStatus(&ownershipMainG)) != _Grunnable {
						ownershipFatal()
					}
					ownershipFileState = ownershipFileScheduled
					if gp == nil {
						gp = &ownershipMainG
					} else {
						ownershipPublish(&ownershipMainG)
					}
				}
				if gp == nil {
					gp = ownershipNext() // worker descriptor completions
				}
			}
			// Timers, readiness waits and runnable workers need progress while main
			// sleeps in the kernel. For a compute batch, overlap the
			// call when possible. Decide before submitting any worker
			// so the batch reserves the same slots through its join.
			if ownershipFileState == ownershipFileWaiting {
				if h.main.state != ownershipIdle || h.main.payload != nil || atomic.Load(ownershipStatus(&ownershipMainG)) != _Gwaiting {
					ownershipFatal()
				}
				kind := ownershipFileJob
				if overlap || h.timers.root != 0 || h.polls.wait.head != 0 || h.files.active != 0 {
					kind = ownershipRequiredFileJob
				}
				compute := false
				if kind == ownershipFileJob && gp != nil {
					worker := ownershipWorkerAt(gp.goid - 1)
					compute = worker.box.state == ownershipComputing || gp.stack.lo == 0 && worker.compute
				}
				if kind == ownershipRequiredFileJob || compute {
					overlap = false
					ownershipFileState = ownershipFileActive
					atomic.Store(ownershipStatus(&ownershipMainG), _Grunnable)
					if !ownershipSubmit(&ownershipAux[ownershipFileThread], 1, kind) {
						// No helper observed the job. Keep the original
						// call pending until the scheduler can run it.
						atomic.Store(ownershipStatus(&ownershipMainG), _Gwaiting)
						ownershipFileState = ownershipFileWaiting
					} else if gp == nil {
						// The next poll can now sleep until a completion
						// or the earliest timer.
						continue
					}
				}
			}
			// A borrowed dispatch may just have installed a timer. First
			// commit its park before a wake can make that G runnable.
			if !completed && h.timers.root != 0 {
				ownershipWakeTimers(gp == nil && h.polls.wait.head == 0 && ownershipFileState != ownershipFileActive && h.files.active == 0)
				if gp == nil {
					gp = ownershipNext()
				}
			}
		} else if parks != 0 {
			gp, completed = parks.ptr(), true
		} else if pending != nil {
			t := pending
			gp, completed = t.pending.ptr(), t.finished
			t.pending, t.finished = 0, false
			pending, t.batch = t.batch, nil
		} else {
			gp, retry = retry, nil
		}
		// All helper batches have joined and the run queue is empty.
		// A pending file call is an external source of progress. It
		// belongs to main alone, with no other waiter to wake it.
		if gp == nil && ownershipFileState == ownershipFileWaiting {
			gp = &ownershipMainG
			if h.main.state != ownershipIdle || h.main.payload != nil || atomic.Load(ownershipStatus(gp)) != _Gwaiting {
				ownershipFatal()
			}
			ownershipFileState = ownershipFileScheduled
			atomic.Store(ownershipStatus(gp), _Grunnable)
		}
		if gp == nil {
			if h.polls.wait.head != 0 {
				continue // timeout or readiness raced a timer
			}
			// Diagnose deadlock only after accounting for every live G.
			if atomic.Load(ownershipStatus(&ownershipMainG)) != _Gwaiting {
				ownershipFatal()
			}
			for i := uint64(0); i < h.slots; i++ {
				status := atomic.Load(ownershipStatus(&ownershipWorkerAt(i).g))
				if status != _Gidle && status != _Gwaiting {
					ownershipFatal()
				}
			}
			deadlocked = true
			break
		}
		if completed {
			parks, gp.schedlink = gp.schedlink, 0
		}
		// Main can rendezvous with a producer between any two launches.
		// Keep detached stacks across these handoffs until the group drains.
		if gp == &ownershipMainG && !ownershipIdleStacks.run.stream && ownershipIdleStacks.run.retired.size != 0 {
			ownershipFlushStacks(&ownershipIdleStacks.run, false)
		}
		own := &h.main
		delay := &mainDelay
		var parallel uint
		var polls uint8
		if gp != &ownershipMainG {
			worker := ownershipWorkerAt(gp.goid - 1)
			if gp.goid == 0 || gp.goid > h.slots || gp != &worker.g {
				ownershipFatal()
			}
			// A loop marker can execute in parallel. Only the scheduler
			// publishes the hint, after the worker has returned to it.
			if worker.recurring {
				ownershipIdleStacks.run.stream = true
			}
			own = &worker.box
			delay = &worker.trimDelay
			if own.state == ownershipInFile {
				if worker.file != nil || gp.stack.lo == 0 {
					ownershipFatal()
				}
				own.state = ownershipIdle
				// The completion has already taken its turn in the
				// runnable queue. Give it the same bounded interval
				// as a helper returning from a descriptor call.
				polls = ownershipPollInterval - 1
			}
			// A helper can park before touching the scheduler's queues.
			// Retry that operation here, after every peer has returned.
			if completed && own.state == ownershipIdle && atomic.Load(ownershipStatus(gp)) == _Grunnable {
				completed = false
			}
			compute := own.state == ownershipComputing
			if gp.stack.lo == 0 {
				// A queued launch owns no stack until its first dispatch.
				if atomic.Load(ownershipStatus(gp)) != _Grunnable || own.state != ownershipIdle {
					ownershipFatal()
				}
				atomic.Store(ownershipStatus(gp), _Gidle)
				ownershipStartWorker(gp)
				compute = worker.compute
			}
			// A failed submission can leave earlier helpers running.
			// Do not dequeue more work until the entire batch is consumed.
			if compute && !completed && !queued && helpers != 0 {
				ownershipBatchActive = true
				first := &ownershipAux[0]
				slot, tail := &first, &pending
				for parallel < helpers {
					next := ownershipNext()
					if next == nil {
						break
					}
					// A completed file job still owns its M until the
					// scheduler has detached the completion list.
					for *slot != nil && (*slot).file != 0 {
						slot = &(*slot).more
					}
					if !ownershipTryParallel(gp, next, h.slots, slot) {
						retry = next
						break
					}
					*tail = *slot
					tail = &(*slot).batch
					parallel++
					slot = &(*slot).more
				}
				if parallel == 0 {
					ownershipBatchActive = false
				}
			}
		}
		for !completed {
			// A poll allowance belongs to one dispatch. Never pass
			// the unused part of a time slice to the next goroutine.
			ownershipPollBudget = polls
			polls = 0
			ownershipDispatch(gp)
			if parallel == 0 {
				break
			}
			for t := pending; t != nil; t = t.batch {
				next := t.pending.ptr()
				if next == nil || t.file != 0 || ownershipWaitThread(t, uint32(next.goid)) != 0 {
					ownershipFatal()
				}
				status := atomic.Load(ownershipStatus(next))
				if next.m != nil || status != _Grunnable && status != _Gdead && status != _Gsyscall {
					ownershipFatal()
				}
				// A helper at the end of its time slice already has a
				// runnable continuation. Publish it once, after joining
				// the batch. Only a retry runs immediately on the primary M.
				t.finished = status != _Grunnable || ownershipWorkerAt(next.goid-1).box.state == ownershipComputing
			}
			ownershipBatchActive = false
			// A failed buffer attempt parks before touching a wait
			// queue. Retry on the primary M after joining the helpers.
			if atomic.Load(ownershipStatus(gp)) != _Grunnable || own.state != ownershipIdle {
				break
			}
			parallel = 0
		}
		// The batch has joined and gp is detached. Trim before
		// publishing a runnable continuation or parking a waiter.
		// A loop can yield indefinitely without ever blocking.
		status := atomic.Load(ownershipStatus(gp))
		runnable := own.state == ownershipComputing || own.state == ownershipYielding
		if status != _Gdead && gp.stack.hi-gp.stack.lo > ownershipTrimThreshold {
			if runnable && *delay != 0 {
				*delay--
			} else if ownershipShrinkStack(gp) {
				*delay = ownershipTrimDelay
			}
		}
		// A probe has completed its syscall without borrowing an M.
		// Queue the detached frame like any other file completion.
		// It still owns the borrowed buffers until the call returns.
		polled := status == _Gsyscall && gp.waitreason == waitReasonIOWait
		if polled {
			if own.state != ownershipIdle || own.payload != nil || gp.m != nil {
				ownershipFatal()
			}
			gp.waitreason = waitReasonZero
			if gp != &ownershipMainG {
				own.state = ownershipInFile
			}
			if interest := ownershipPollSlot(gp); ownershipPollSubmit(&h.polls, interest) {
				ownershipQueuePoll(gp, *interest)
				status = _Gwaiting
			} else {
				status, runnable = _Grunnable, true
			}
			atomic.Store(ownershipStatus(gp), status)
		}
		// A descriptor job is itself the only source of progress if
		// all other Gs are blocked and no timer or helper can wake them.
		// Include returned parks, dequeued work and pending launches. The
		// run queue always drains its overflow before the ring empties.
		if status == _Gsyscall && gp != &ownershipMainG && pending == nil && retry == nil && parks == 0 && h.requested == launched &&
			ownershipFileState == ownershipFileScheduled && h.files.active == 0 && h.timers.root == 0 && h.polls.wait.head == 0 &&
			ownershipP.runqhead == ownershipP.runqtail {
			if own.state != ownershipIdle || own.payload != nil || gp.m != nil {
				ownershipFatal()
			}
			atomic.Store(ownershipStatus(gp), _Grunnable)
			ownershipDispatch(gp)
			// ownershipEndFile parks at the same boundary that a helper
			// would use. Rejoin the ordinary runnable publication below.
			status = atomic.Load(ownershipStatus(gp))
			if gp.m != nil || status != _Grunnable || own.state != ownershipIdle {
				ownershipFatal()
			}
			runnable = true
		}
		if status == _Gdead {
			if own.state != ownershipIdle || own.payload != nil {
				ownershipFatal()
			}
			if gp == &ownershipMainG {
				break
			}
			ownershipStackFree(gp)
			// No worker may retain a queue link or borrowed offer after
			// its last dispatch. The scheduler has joined every auxiliary
			// thread in this batch before it can count the worker dead.
			worker := ownershipWorkerAt(gp.goid - 1)
			ownershipDropArgs(worker)
			worker.trimDelay = 0
			if worker.treeRoot != 0 {
				ownershipRetireChild(worker)
			}
			node := &worker.wait.link
			if !ownershipWaitNodeOK(node, nil) || node.next != nil || node.prev != nil {
				ownershipFatal()
			}
			if sel := worker.selection; sel != nil {
				if sel.queued || sel.offered|sel.messages != 0 || sel.send|sel.recv != 0 || sel.links != (ownershipSelectorQueue{}) {
					ownershipFatal()
				}
				worker.selection = nil
			}
			own.ownershipWait = ownershipWait{}
			// A returned root remains the join anchor for its descendants.
			if worker.descendants == 0 {
				ownershipRecycleWorker(worker)
			}
			retired++
			if h.files.total > ownershipInlineThreads-1 {
				ownershipTrimFiles(max(launched-retired, h.files.borrowed+ownershipInlineThreads-1))
			}
			// Completion sends use enough buffer space for all launches.
			// They finish on this M before the awakened main can run.
			// The last running parent may have left a child to publish
			// below. Keep the directory and its capture records live
			// until the final requested worker has also retired.
			if retired == launched && launched == h.requested {
				if ownershipIdleStacks.run.queued != 0 || ownershipIdleStacks.run.unused != 0 {
					ownershipFatal()
				}
				if ownershipAux[len(ownershipAux)-1].more != nil {
					ownershipTrimThreads()
				}
				if h.slots > ownershipabi.InlineWorkers {
					ownershipReleaseWorkers()
				}
				ownershipIdleStacks.run.wide = false
				ownershipIdleStacks.run.stream = false
				h.requested, h.slots, h.free = 0, 0, 0
				launched, retired = 0, 0
			}
		} else if status == _Gsyscall {
			// The whole batch has detached. Only the descriptor
			// helper may resume this frame until its acknowledgment.
			if own.state != ownershipIdle || own.payload != nil || gp.m != nil {
				ownershipFatal()
			}
			if gp == &ownershipMainG {
				if ownershipFileState != ownershipFileScheduled {
					ownershipFatal()
				}
				ownershipFileState = ownershipFileWaiting
				atomic.Store(ownershipStatus(gp), _Gwaiting)
			} else {
				atomic.Store(ownershipStatus(gp), _Grunnable)
				// A stream of immediate completions must not postpone
				// main indefinitely, even if the next poll drains them all.
				if ownershipFileState == ownershipFileWaiting {
					overlap = true
				}
				// Staging requires a trip through ownershipFileReady
				// before the next dispatch, including a retry of main.
				stage := pending == nil && retry == nil && parks == 0
				ownershipStartFile(ownershipWorkerAt(gp.goid-1), stage, ownershipP.runqtail-ownershipP.runqhead)
			}
		} else if runnable {
			// Neither boundary has a wait node or an unmatched payload.
			// Requeue once. Only compute boundaries can start a batch.
			if gp == &ownershipMainG && !polled && own.state != ownershipYielding || own.payload != nil {
				ownershipFatal()
			}
			if (polled || own.state == ownershipYielding) && ownershipFileState == ownershipFileWaiting {
				overlap = true
			}
			ownershipPublish(gp)
		} else if !polled {
			if own.state != ownershipJoining && own.state != ownershipSleeping && own.state != ownershipSending && own.state != ownershipReceiving && own.state != ownershipSelecting {
				ownershipFatal()
			}
			atomic.Store(ownershipStatus(gp), _Gwaiting)
		}
		if h.requested < launched {
			ownershipFatal()
		}
		ownershipIdleStacks.run.queued += h.requested - launched
		for launched < h.requested {
			id := h.first
			if id == 0 || uint64(id) > h.slots {
				ownershipFatal()
			}
			w := ownershipWorkerAt(uint64(id) - 1)
			if w.goid != 0 {
				ownershipFatal()
			}
			h.first, w.nextSlot = w.nextSlot, 0
			launched++
			wp := &w.g
			wp.goid = uint64(id)
			atomic.Store(ownershipStatus(wp), _Grunnable)
			ownershipPublish(wp)
		}
		if h.first != 0 {
			ownershipFatal()
		}
		h.last = 0
	}

	ownershipStopThreads(&h.files)

	// Retire all scheduler links before freeing any worker records.
	h.polls.packed, h.polls.last, h.polls.used = 0, 0, 0
	h.polls.retry = ownershipPollRetry{}
	h.polls.wait = gQueue{}
	h.timers = ownershipTimers{}

	// First detach all waiters. Matched workers are already runnable and
	// must not be published twice. A queued but unstarted G has no owners.
	// Main also has a suspended exchange when the program deadlocks.
	for i := uint64(0); i <= h.slots; i++ {
		wp, own := &ownershipMainG, &h.main
		if i == 0 {
			if !deadlocked {
				continue
			}
		} else {
			worker := ownershipWorkerAt(i - 1)
			wp, own = &worker.g, &worker.box
			// Main's return terminates outstanding system calls with
			// the process. Never join a blocked descriptor, invalidate
			// its buffer or run its caller after main has returned.
			if own.state == ownershipInFile || wp.stack.lo == 0 {
				continue
			}
		}
		state := own.state
		ownershipWaitCancel(wp, state, own.channel)
		own.state = ownershipCancelled
		if state != ownershipMatched && state != ownershipComputing && state != ownershipYielding {
			ownershipReady(wp)
		} else if atomic.Load(ownershipStatus(wp)) != _Grunnable {
			ownershipFatal()
		}
	}

	// Resume suspended exchanges solely into compiler-generated cleanup.
	// Do not start new user code after main returns.
	for {
		wp := ownershipNext()
		if wp == nil {
			break
		}
		if atomic.Load(ownershipStatus(wp)) != _Grunnable {
			ownershipFatal()
		}
		own := &h.main
		if wp != &ownershipMainG {
			worker := ownershipWorkerAt(wp.goid - 1)
			if wp.goid == 0 || wp.goid > h.slots || wp != &worker.g {
				ownershipFatal()
			}
			if wp.stack.lo == 0 {
				atomic.Store(ownershipStatus(wp), _Gidle)
				continue
			}
			own = &worker.box
			if own.state == ownershipInFile {
				continue
			}
		} else if !deadlocked {
			ownershipFatal()
		}
		if own.state != ownershipCancelled {
			ownershipFatal()
		}
		ownershipDispatch(wp)
		if atomic.Load(ownershipStatus(wp)) != _Gdead || own.state != ownershipCancelled || own.payload != nil {
			ownershipFatal()
		}
		if wp != &ownershipMainG {
			ownershipStackFree(wp)
		}
	}
	if atomic.Load(ownershipStatus(&ownershipMainG)) != _Gdead || h.main.payload != nil || h.selectors.next != 0 || h.selectors.prev != 0 {
		ownershipFatal()
	}
	h.main.ownershipWait = ownershipWait{}
	n := &ownershipNativeWait
	if !ownershipWaitNodeOK(&n.main.link, nil) || n.main.link.next != nil || n.main.link.prev != nil {
		ownershipFatal()
	}
	for i := uint64(0); i < h.slots; i++ {
		worker := ownershipWorkerAt(i)
		if worker.box.state == ownershipInFile {
			continue
		}
		wp, node := &worker.g, &worker.wait.link
		if atomic.Load(ownershipStatus(wp)) != _Gidle || wp.stack.lo != 0 || worker.box.payload != nil ||
			!ownershipWaitNodeOK(node, nil) || node.next != nil || node.prev != nil {
			ownershipFatal()
		}
		worker.box.ownershipWait = ownershipWait{}
	}
	ownershipFlushStacks(&ownershipIdleStacks.run, true)
	return deadlocked
}

// Run after the scheduler has joined the compute helpers and detached
// all workers except those still in file calls. Returning to the entry
// stub first keeps the dispatch frame off the buffer destruction path.
//
//go:nosplit
//go:nowritebarrierrec
func ownershipShutdown(deadlocked bool) {
	ownershipReleaseChannels()
	// All entry adapters have either finished reading their scalar
	// arguments or can no longer start, even for blocked file calls.
	for i := uint64(0); i < ownershipHandoff.slots; i++ {
		ownershipDropArgs(ownershipWorkerAt(i))
	}
	// A descriptor M may still be using its embedded G.
	if ownershipHandoff.files.active == 0 {
		ownershipReleaseWorkers()
	}
	if ownershipIdleStacks.active {
		ownershipCycleStacks(false)
	}
	ownershipStackFree(&ownershipMainG)
	if deadlocked {
		ownershipWrite("fatal error: all goroutines are asleep - deadlock!\n")
		ownershipFatal()
	}
}

// Every node linked into these two queues belongs to the checked runtime.
// The channel and node fields give the upstream channel methods their native layout.
// The wrappers keep a managed channel or sudog from entering this API.
type ownershipNativeChannel struct {
	_       notInHeap
	channel hchan
}

type ownershipWaitNode struct {
	_    notInHeap
	link sudog
}

func ownershipWaitQueue(c *ownershipNativeChannel, send bool) *waitq {
	if send {
		return &c.channel.sendq
	}
	return &c.channel.recvq
}

// A raw tagged runtime may contain ordinary barriered wrappers when its
// dependencies were built without inline bodies. The ownership linker
// admits only the exact relocation-free specialization of each wrapper.
//
//go:nosplit
//go:noinline
//go:yeswritebarrierrec
func ownershipWaitPut(c *ownershipNativeChannel, send bool, s *ownershipWaitNode) {
	ownershipWaitQueue(c, send).enqueue(&s.link)
}

//go:nosplit
//go:noinline
//go:yeswritebarrierrec
func ownershipWaitTake(c *ownershipNativeChannel, send bool) *sudog {
	return ownershipWaitQueue(c, send).dequeue()
}

//go:nosplit
//go:noinline
//go:yeswritebarrierrec
func ownershipWaitRemove(c *ownershipNativeChannel, send bool, s *ownershipWaitNode) {
	ownershipWaitQueue(c, send).dequeueSudoG(&s.link)
}

// The mailboxes hold data and cancellation state. The native channel
// queues hold the corresponding waiters, one stable sudog per goroutine.
type ownershipWaitState struct {
	main ownershipWaitNode
}

var ownershipNativeWait ownershipWaitState

// The table and sudog nodes have stable addresses. Neither stack addresses
// nor application data enter the native wait queues.
func ownershipWaitNodeOK(n *sudog, gp *g) bool {
	return n.g == gp && !n.isSelect && n.elem.vp == nil && n.elem.vu == 0 && n.c.vp == nil && n.c.vu == 0
}

func ownershipWaitLinks(q *waitq, first, last *sudog) bool {
	return q.first == first && q.last == last && (first == nil) == (last == nil) &&
		(first == nil || first.prev == nil && last.next == nil)
}

// Return a mailbox and its waiter, a buffer slot with no waiter, or nil
// after linking the current G. No scheduling occurs until the caller has
// finished transferring the value and publishing any matched G.
//
//go:noinline
//go:nosplit
//go:nowritebarrierrec
func ownershipWaitMatch(current *g, own *ownershipMailbox, sending bool) (*ownershipMailbox, *g) {
	n, state := &ownershipNativeWait, &ownershipHandoff
	i := own.channel
	ch := ownershipChannelAt(i)
	q, h := &ch.native, &ch.state
	self, gp := &n.main, &ownershipMainG
	if own != &state.main {
		worker := ownershipWorkerAt(current.goid - 1)
		self, gp = &worker.wait, &worker.g
		if own != &worker.box {
			ownershipFatal()
		}
	}
	if current != gp || !ownershipWaitNodeOK(&self.link, nil) || self.link.next != nil || self.link.prev != nil {
		ownershipFatal()
	}
	match := ownershipWaitQueue(q, !sending)
	block := ownershipWaitQueue(q, sending)
	var peer *ownershipMailbox
	var waiter *g
	if match.first != nil {
		// Identify a peer from its stable node address before dereferencing
		// its g. No other runtime goroutine can enter these queues.
		opposite := match.first
		peer, waiter = &state.main, &ownershipMainG
		if opposite != &n.main.link {
			owner := ownershipWaitOwner(opposite)
			peer, waiter = &owner.box, &owner.g
		}
		if peer.channel != own.channel || waiter == gp || !ownershipWaitNodeOK(opposite, waiter) || opposite.prev != nil ||
			(sending && peer.state != ownershipReceiving) || (!sending && peer.state != ownershipSending) ||
			!ownershipWaitLinks(block, nil, nil) {
			ownershipFatal()
		}
		next := opposite.next
		sg := ownershipWaitTake(q, !sending)
		if sg != opposite || match.first != next || (next == nil) != (match.last == nil) ||
			next != nil && next.prev != nil || sg.next != nil || sg.prev != nil {
			ownershipFatal()
		}
		setGNoWB(&sg.g, nil)
	} else if match.last != nil {
		ownershipFatal()
	} else if h.selectArms != 0 {
		peer, waiter = ownershipSelectPeer(i, sending, true)
	}
	if peer != nil {
		if h.capacity != 0 && !sending {
			// A sender blocked on a full buffer. Give the receiver the
			// oldest item and install that sender's payload at the tail.
			msg := ownershipBufferSlot(h, ownershipRotate)
			peer.word, msg.word = msg.word, peer.word
			peer.payload, msg.payload = msg.payload, peer.payload
		}
		return peer, waiter
	}
	if sending && h.count < h.capacity {
		return ownershipBufferSlot(h, ownershipEnqueue), nil
	}
	if !sending && h.count != 0 {
		return ownershipBufferSlot(h, ownershipDequeue), nil
	}
	first, last := block.first, block.last
	if !ownershipWaitLinks(block, first, last) {
		ownershipFatal()
	}
	setGNoWB(&self.link.g, gp)
	ownershipWaitPut(q, sending, self)
	if first == nil {
		first = &self.link
	}
	if !ownershipWaitLinks(block, first, &self.link) || self.link.prev != last || last != nil && last.next != &self.link {
		ownershipFatal()
	}
	return nil, nil
}

// A matched G is already out of its queue. Remove an unmatched G from
// exactly its own queue before returning its undelivered payload.
//
//go:noinline
//go:nosplit
//go:nowritebarrierrec
func ownershipWaitCancel(gp *g, state uint8, channel uint32) {
	n := &ownershipNativeWait
	w := &n.main
	if gp != &ownershipMainG {
		w = &ownershipWorkerAt(gp.goid - 1).wait
	}
	if state == ownershipJoining || state == ownershipSleeping || state == ownershipMatched || state == ownershipSelecting || state == ownershipComputing || state == ownershipYielding {
		if !ownershipWaitNodeOK(&w.link, nil) || w.link.next != nil || w.link.prev != nil {
			ownershipFatal()
		}
		return
	}
	send := state == ownershipSending
	if !send && state != ownershipReceiving || !ownershipWaitNodeOK(&w.link, gp) {
		ownershipFatal()
	}
	ch := &ownershipChannelAt(channel).native
	q := ownershipWaitQueue(ch, send)
	first, last := q.first, q.last
	prev, next := w.link.prev, w.link.next
	if (prev == nil) != (first == &w.link) || (next == nil) != (last == &w.link) ||
		prev != nil && prev.next != &w.link || next != nil && next.prev != &w.link {
		ownershipFatal()
	}
	if first == &w.link {
		first = next
	}
	if last == &w.link {
		last = prev
	}
	ownershipWaitRemove(ch, send, w)
	if !ownershipWaitLinks(q, first, last) || w.link.prev != nil || w.link.next != nil ||
		prev != nil && prev.next != next || next != nil && next.prev != prev {
		ownershipFatal()
	}
	setGNoWB(&w.link.g, nil)
}
