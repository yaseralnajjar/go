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
	word   uint64
	state  uint8
	closed bool // a blocked receiver was woken without a value
}

const (
	ownershipIdle = iota
	ownershipSending
	ownershipReceiving
	ownershipMatched
	ownershipCancelled
)

// A non-nil payload is an allocator object owned by this mailbox.
// Scalar exchanges only access the embedded wait record.
type ownershipMailbox struct {
	ownershipWait
	payload *notInHeap
}

const (
	ownershipQueueLimit = ownershipabi.MaxWorkers + 1
	ownershipWorkerMask = ownershipabi.MaxWorkers - 1
	ownershipBufferMask = ownershipabi.MaxBuffered - 1
)

type ownershipChannel struct {
	main                  ownershipMailbox
	worker                [ownershipabi.MaxWorkers]ownershipMailbox
	requested             uint64
	capacity, head, count uintptr
	elemBytes             uintptr // zero for a scalar channel
	closed                bool
	buffer                [ownershipabi.MaxBuffered]ownershipMailbox
}

var ownershipHandoff ownershipChannel
var ownershipWorkerG [ownershipabi.MaxWorkers]g

// One OS thread has exclusive access to this P's local run queue. No syscall,
// preemption, background runtime worker or work stealer can publish to it.
var ownershipP p

func ownershipStartMain()
func ownershipStartWorker(gp *g)
func ownershipDispatch(gp *g)
func ownershipPark(status uint32)
func ownershipWrite(s string)

//go:nosplit
//go:noinline
func ownershipSharedChan(capacity, elemBytes uintptr) unsafe.Pointer {
	h := &ownershipHandoff
	if getg() == &ownershipMainG {
		if capacity > ownershipabi.MaxBuffered || h.requested != 0 {
			ownershipFatal()
		}
		h.capacity, h.elemBytes = capacity, elemBytes
	}
	return unsafe.Pointer(h)
}

//go:nosplit
//go:noinline
func ownershipChanReady(sending bool) bool {
	h, q := &ownershipHandoff, &ownershipNativeWait.channel.channel
	if sending {
		return h.count < h.capacity || q.recvq.first != nil
	}
	return h.closed || h.count != 0 || q.sendq.first != nil
}

//go:nosplit
//go:noinline
func ownershipChanInfo(capacity bool) int {
	if capacity {
		return int(ownershipHandoff.capacity)
	}
	return int(ownershipHandoff.count)
}

//go:nosplit
//go:noinline
func ownershipWorkerID() int { return int(getg().goid) }

//go:nosplit
//go:noinline
func ownershipSpawn() {
	if getg() != &ownershipMainG || ownershipHandoff.requested >= ownershipabi.MaxWorkers {
		ownershipFatal()
	}
	ownershipHandoff.requested++
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchange(channel unsafe.Pointer, value uint64, sending bool) (uint64, bool) {
	if getg() != &ownershipMainG || channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	word, cancelled, _ := ownershipExchangeCore(&ownershipHandoff.main, value, sending)
	return word, cancelled
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWorkerExchange(channel unsafe.Pointer, value uint64, sending bool) (uint64, bool) {
	slot := (getg().goid - 1) & ownershipWorkerMask
	if getg() != &ownershipWorkerG[slot] || channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	word, cancelled, _ := ownershipExchangeCore(&ownershipHandoff.worker[slot], value, sending)
	return word, cancelled
}

//go:nosplit
//go:noinline
func ownershipCaller(channel unsafe.Pointer) *ownershipMailbox {
	h := &ownershipHandoff
	if channel != unsafe.Pointer(h) || h.elemBytes != 0 {
		ownershipFatal()
	}
	gp := getg()
	if gp == &ownershipMainG {
		return &h.main
	}
	slot := (gp.goid - 1) & ownershipWorkerMask
	if gp != &ownershipWorkerG[slot] {
		ownershipFatal()
	}
	return &h.worker[slot]
}

// The checked sender has exclusive close rights. All queued receivers
// are waiting on an empty channel. Preserve matched values and let later
// receives drain any buffered messages before observing the closed state.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipClose(channel unsafe.Pointer) {
	h, q := &ownershipHandoff, &ownershipNativeWait.channel.channel
	own := ownershipCaller(channel)
	if h.closed || own.state != ownershipIdle || q.sendq.first != nil || q.recvq.first != nil && h.count != 0 {
		ownershipFatal()
	}
	h.closed = true
	for q.recvq.first != nil {
		peer, gp := ownershipWaitMatch(own, true)
		if gp == nil || peer == nil {
			ownershipFatal()
		}
		peer.word, peer.closed, peer.state = 0, true, ownershipMatched
		ownershipReady(gp)
	}
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipReceive(channel unsafe.Pointer) (uint64, bool, bool) {
	return ownershipExchangeCore(ownershipCaller(channel), 0, false)
}

// Return the value, cancellation status and receive success separately.
// A matched receive remains successful even if close precedes resumption.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangeCore(own *ownershipMailbox, value uint64, sending bool) (uint64, bool, bool) {
	h := &ownershipHandoff
	if own.state != ownershipIdle || sending && h.closed {
		ownershipFatal()
	}
	if h.closed && h.count == 0 {
		return 0, false, false
	}
	if peer, gp := ownershipWaitMatch(own, sending); peer != nil {
		if sending {
			peer.word = value
			value = 0
		} else {
			value = peer.word
		}
		if gp != nil {
			peer.state = ownershipMatched
			ownershipReady(gp)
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
	if getg() != &ownershipMainG || channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	return ownershipExchangePointerCore(&ownershipHandoff.main, value, sending)
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWorkerExchangePointer(channel unsafe.Pointer, value *notInHeap, sending bool) (*notInHeap, bool) {
	slot := (getg().goid - 1) & ownershipWorkerMask
	if getg() != &ownershipWorkerG[slot] || channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	return ownershipExchangePointerCore(&ownershipHandoff.worker[slot], value, sending)
}

// Transfer each payload by taking and clearing the same slot. A matched
// sender can still be suspended while its receiver has already freed or
// forwarded the object. Its mailbox must then hold nil.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangePointerCore(own *ownershipMailbox, value *notInHeap, sending bool) (*notInHeap, bool) {
	if own.state != ownershipIdle || own.payload != nil || sending != (value != nil) {
		ownershipFatal()
	}
	if peer, gp := ownershipWaitMatch(own, sending); peer != nil {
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
	if own.state != ownershipMatched || sending != (result == nil) {
		ownershipFatal()
	}
	own.state = ownershipIdle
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

// Publish a transition to runnable. The native batch operation leaves an
// unqueued suffix in q if the local ring is full.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipPublish(gp *g) {
	head, tail := ownershipP.runqhead, ownershipP.runqtail
	if gp == nil || gp.schedlink != 0 || atomic.Load(ownershipStatus(gp)) != _Grunnable ||
		tail-head >= ownershipabi.MaxWorkers+1 || ownershipP.runnext != 0 {
		ownershipFatal()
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

//go:nosplit
//go:nowritebarrierrec
func ownershipSchedule() {
	h := &ownershipHandoff
	var launched uint64
	var deadlocked bool
	ownershipStartMain()
	ownershipPublish(&ownershipMainG)
	for {
		gp := ownershipTake()
		if gp == nil {
			// Diagnose deadlock only after accounting for every live G.
			if atomic.Load(ownershipStatus(&ownershipMainG)) != _Gwaiting {
				ownershipFatal()
			}
			for i := uint64(0); i < launched; i++ {
				status := atomic.Load(ownershipStatus(&ownershipWorkerG[i&ownershipWorkerMask]))
				if status != _Gidle && status != _Gwaiting {
					ownershipFatal()
				}
			}
			deadlocked = true
			break
		}
		own := &h.main
		if gp != &ownershipMainG {
			slot := (gp.goid - 1) & ownershipWorkerMask
			if gp.goid == 0 || gp.goid > launched || gp != &ownershipWorkerG[slot] {
				ownershipFatal()
			}
			own = &h.worker[slot]
			if gp.stack.lo == 0 {
				// A queued launch owns no stack until its first dispatch.
				if atomic.Load(ownershipStatus(gp)) != _Grunnable || own.state != ownershipIdle {
					ownershipFatal()
				}
				atomic.Store(ownershipStatus(gp), _Gidle)
				ownershipStartWorker(gp)
			}
		}
		ownershipDispatch(gp)
		if atomic.Load(ownershipStatus(gp)) == _Gdead {
			if own.state != ownershipIdle || own.payload != nil {
				ownershipFatal()
			}
			if gp == &ownershipMainG {
				break
			}
			ownershipStackFree(gp)
		} else {
			if own.state != ownershipSending && own.state != ownershipReceiving {
				ownershipFatal()
			}
			atomic.Store(ownershipStatus(gp), _Gwaiting)
		}
		for launched < h.requested {
			wp := &ownershipWorkerG[launched&ownershipWorkerMask]
			launched++
			wp.goid = launched
			atomic.Store(ownershipStatus(wp), _Grunnable)
			ownershipPublish(wp)
		}
	}

	// First detach all waiters. Matched workers are already runnable and
	// must not be published twice. A queued but unstarted G has no owners.
	// Main also has a suspended exchange when the program deadlocks.
	for i := uint64(0); i <= launched; i++ {
		wp, own := &ownershipMainG, &h.main
		if i == 0 {
			if !deadlocked {
				continue
			}
		} else {
			slot := (i - 1) & ownershipWorkerMask
			wp, own = &ownershipWorkerG[slot], &h.worker[slot]
			if wp.stack.lo == 0 {
				continue
			}
		}
		state := own.state
		ownershipWaitCancel(wp, state)
		own.state = ownershipCancelled
		if state != ownershipMatched {
			ownershipReady(wp)
		} else if atomic.Load(ownershipStatus(wp)) != _Grunnable {
			ownershipFatal()
		}
	}

	// Resume suspended exchanges solely into compiler-generated cleanup.
	// Do not start new user code after main returns.
	for {
		wp := ownershipTake()
		if wp == nil {
			break
		}
		if atomic.Load(ownershipStatus(wp)) != _Grunnable {
			ownershipFatal()
		}
		own := &h.main
		if wp != &ownershipMainG {
			slot := (wp.goid - 1) & ownershipWorkerMask
			if wp.goid == 0 || wp.goid > launched || wp != &ownershipWorkerG[slot] {
				ownershipFatal()
			}
			if wp.stack.lo == 0 {
				atomic.Store(ownershipStatus(wp), _Gidle)
				continue
			}
			own = &h.worker[slot]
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
	if atomic.Load(ownershipStatus(&ownershipMainG)) != _Gdead || h.main.payload != nil {
		ownershipFatal()
	}
	h.main.ownershipWait = ownershipWait{}
	n := &ownershipNativeWait
	if !ownershipWaitLinks(&n.channel.channel.sendq, nil, nil) || !ownershipWaitLinks(&n.channel.channel.recvq, nil, nil) ||
		!ownershipWaitNodeOK(&n.main.link, nil) || n.main.link.next != nil || n.main.link.prev != nil {
		ownershipFatal()
	}
	for i := uint64(0); i < launched; i++ {
		slot := i & ownershipWorkerMask
		wp := &ownershipWorkerG[slot]
		node := &n.worker[slot].link
		if atomic.Load(ownershipStatus(wp)) != _Gidle || wp.stack.lo != 0 || h.worker[slot].payload != nil ||
			!ownershipWaitNodeOK(node, nil) || node.next != nil || node.prev != nil {
			ownershipFatal()
		}
		h.worker[slot].ownershipWait = ownershipWait{}
	}
	// The channel is now the sole owner of any undelivered objects.
	for h.count != 0 {
		msg := &h.buffer[h.head&ownershipBufferMask]
		if h.elemBytes != 0 {
			ownershipFree(unsafe.Pointer(msg.payload), h.elemBytes)
			msg.payload = nil
		}
		h.head++
		if h.head == h.capacity {
			h.head = 0
		}
		h.count--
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
// queues hold the corresponding waiters, one static sudog per goroutine.
type ownershipWaitState struct {
	channel ownershipNativeChannel
	main    ownershipWaitNode
	worker  [ownershipabi.MaxWorkers]ownershipWaitNode
}

var ownershipNativeWait ownershipWaitState

// The channel and sudog nodes have static storage. Neither stack addresses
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
func ownershipWaitMatch(own *ownershipMailbox, sending bool) (*ownershipMailbox, *g) {
	n, h := &ownershipNativeWait, &ownershipHandoff
	self, gp := &n.main, &ownershipMainG
	if own != &h.main {
		slot := (getg().goid - 1) & ownershipWorkerMask
		self, gp = &n.worker[slot], &ownershipWorkerG[slot]
		if own != &h.worker[slot] {
			ownershipFatal()
		}
	}
	if getg() != gp || !ownershipWaitNodeOK(&self.link, nil) || self.link.next != nil || self.link.prev != nil {
		ownershipFatal()
	}
	match := ownershipWaitQueue(&n.channel, !sending)
	block := ownershipWaitQueue(&n.channel, sending)
	if match.first != nil {
		// Identify a peer from its stable node address before dereferencing
		// its g. No other runtime goroutine can enter these queues.
		opposite := match.first
		peer, waiter := &h.main, &ownershipMainG
		if opposite != &n.main.link {
			offset := uintptr(unsafe.Pointer(opposite)) - uintptr(unsafe.Pointer(&n.worker[0].link))
			const stride = unsafe.Sizeof(n.worker[0])
			if offset >= unsafe.Sizeof(n.worker) || offset%stride != 0 {
				ownershipFatal()
			}
			slot := (offset / stride) & ownershipWorkerMask
			peer, waiter = &h.worker[slot], &ownershipWorkerG[slot]
		}
		if waiter == gp || !ownershipWaitNodeOK(opposite, waiter) || opposite.prev != nil ||
			(sending && peer.state != ownershipReceiving) || (!sending && peer.state != ownershipSending) ||
			!ownershipWaitLinks(block, nil, nil) {
			ownershipFatal()
		}
		next := opposite.next
		sg := ownershipWaitTake(&n.channel, !sending)
		if sg != opposite || match.first != next || (next == nil) != (match.last == nil) ||
			next != nil && next.prev != nil || sg.next != nil || sg.prev != nil {
			ownershipFatal()
		}
		setGNoWB(&sg.g, nil)
		if h.capacity != 0 && !sending {
			// A sender blocked on a full buffer. Give the receiver the
			// oldest item and install that sender's payload at the tail.
			if h.count != h.capacity {
				ownershipFatal()
			}
			msg := &h.buffer[h.head&ownershipBufferMask]
			peer.word, msg.word = msg.word, peer.word
			peer.payload, msg.payload = msg.payload, peer.payload
			h.head++
			if h.head == h.capacity {
				h.head = 0
			}
		}
		return peer, waiter
	}
	if match.last != nil {
		ownershipFatal()
	}
	if sending && h.count < h.capacity {
		tail := h.head + h.count
		if tail >= h.capacity {
			tail -= h.capacity
		}
		h.count++
		return &h.buffer[tail&ownershipBufferMask], nil
	}
	if !sending && h.count != 0 {
		msg := &h.buffer[h.head&ownershipBufferMask]
		h.head++
		if h.head == h.capacity {
			h.head = 0
		}
		h.count--
		return msg, nil
	}
	first, last := block.first, block.last
	if !ownershipWaitLinks(block, first, last) {
		ownershipFatal()
	}
	setGNoWB(&self.link.g, gp)
	ownershipWaitPut(&n.channel, sending, self)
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
func ownershipWaitCancel(gp *g, state uint8) {
	n := &ownershipNativeWait
	w := &n.main
	if gp != &ownershipMainG {
		w = &n.worker[(gp.goid-1)&ownershipWorkerMask]
	}
	if state == ownershipMatched {
		if !ownershipWaitNodeOK(&w.link, nil) || w.link.next != nil || w.link.prev != nil {
			ownershipFatal()
		}
		return
	}
	send := state == ownershipSending
	if !send && state != ownershipReceiving || !ownershipWaitNodeOK(&w.link, gp) {
		ownershipFatal()
	}
	q := ownershipWaitQueue(&n.channel, send)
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
	ownershipWaitRemove(&n.channel, send, w)
	if !ownershipWaitLinks(q, first, last) || w.link.prev != nil || w.link.next != nil ||
		prev != nil && prev.next != next || next != nil && next.prev != prev {
		ownershipFatal()
	}
	setGNoWB(&w.link.g, nil)
}
