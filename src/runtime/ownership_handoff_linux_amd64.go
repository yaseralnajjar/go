// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// One exchange can be outstanding per G. In particular a second send must
// not overwrite a value matched to a receiver that has yet to resume.
type ownershipWait struct {
	word  uint64
	state uint8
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

type ownershipChannel struct {
	main, worker ownershipMailbox
	pending      bool
}

var ownershipHandoff ownershipChannel
var ownershipWorkerG g

// One OS thread has exclusive access to this P's local run queue. No syscall,
// preemption, background runtime worker or work stealer can publish to it.
var ownershipP p

func ownershipStartMain()
func ownershipStartWorker()
func ownershipDispatch(gp *g)
func ownershipPark(status uint32)
func ownershipWrite(s string)

//go:nosplit
//go:noinline
func ownershipSharedChan() unsafe.Pointer { return unsafe.Pointer(&ownershipHandoff) }

//go:nosplit
//go:noinline
func ownershipSpawn() {
	if getg() != &ownershipMainG || ownershipHandoff.pending || ownershipWorkerG.stack.lo != 0 {
		ownershipFatal()
	}
	ownershipHandoff.pending = true
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchange(channel unsafe.Pointer, value uint64, sending bool) uint64 {
	if getg() != &ownershipMainG || channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	result, cancelled := ownershipExchangeCore(&ownershipHandoff.main, value, sending)
	if cancelled {
		ownershipFatal()
	}
	return result
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWorkerExchange(channel unsafe.Pointer, value uint64, sending bool) (uint64, bool) {
	if getg() != &ownershipWorkerG || channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	return ownershipExchangeCore(&ownershipHandoff.worker, value, sending)
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangeCore(own *ownershipMailbox, value uint64, sending bool) (uint64, bool) {
	if own.state != ownershipIdle {
		ownershipFatal()
	}
	if peer, gp := ownershipWaitMatch(own, sending); peer != nil {
		if sending {
			peer.word = value
			value = 0
		} else {
			value = peer.word
		}
		peer.state = ownershipMatched
		ownershipReady(gp)
		return value, false
	}
	own.state = ownershipReceiving
	if sending {
		own.state, own.word = ownershipSending, value
	}
	ownershipPark(_Grunnable)
	if own.state == ownershipCancelled {
		return 0, true
	}
	if own.state != ownershipMatched {
		ownershipFatal()
	}
	result := own.word
	own.ownershipWait = ownershipWait{}
	return result, false
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangePointer(channel unsafe.Pointer, value *notInHeap, sending bool) *notInHeap {
	if getg() != &ownershipMainG || channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	result, cancelled := ownershipExchangePointerCore(&ownershipHandoff.main, value, sending)
	if cancelled {
		ownershipFatal()
	}
	return result
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWorkerExchangePointer(channel unsafe.Pointer, value *notInHeap, sending bool) (*notInHeap, bool) {
	if getg() != &ownershipWorkerG || channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	return ownershipExchangePointerCore(&ownershipHandoff.worker, value, sending)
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
		peer.state = ownershipMatched
		ownershipReady(gp)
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
	tail := ownershipP.runqtail
	if gp == nil || gp.schedlink != 0 || atomic.Load(ownershipStatus(gp)) != _Grunnable ||
		ownershipP.runqhead != tail || ownershipP.runnext != 0 {
		ownershipFatal()
	}
	u := gp.guintptr()
	q := gQueue{head: u, tail: u, size: 1}
	runqputbatch(&ownershipP, &q)
	if q.size != 0 || q.head != 0 || q.tail != 0 || ownershipP.runqhead != tail || ownershipP.runqtail != tail+1 ||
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
	ownershipStartMain()
	ownershipPublish(&ownershipMainG)
	for {
		gp := ownershipTake()
		if gp == nil {
			// An empty queue is a program deadlock only if no wake was lost.
			if atomic.Load(ownershipStatus(&ownershipMainG)) == _Grunnable ||
				atomic.Load(ownershipStatus(&ownershipWorkerG)) == _Grunnable ||
				ownershipHandoff.main.state == ownershipMatched || ownershipHandoff.worker.state == ownershipMatched {
				ownershipFatal()
			}
			ownershipWrite("fatal error: all goroutines are asleep - deadlock!\n")
			ownershipFatal()
		}
		own := &ownershipHandoff.worker
		if gp == &ownershipMainG {
			own = &ownershipHandoff.main
		} else if gp != &ownershipWorkerG {
			ownershipFatal()
		}
		ownershipDispatch(gp)
		if atomic.Load(ownershipStatus(gp)) == _Gdead {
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
		if ownershipHandoff.pending {
			ownershipHandoff.pending = false
			ownershipStartWorker()
			ownershipPublish(&ownershipWorkerG)
		}
	}
	// Every saved worker continuation is in the exchange core. Resume
	// once into the compiler's drop path, which returns without running
	// user code or defers. A match can still be awaiting dispatch.
	if ownershipWorkerG.stack.lo != 0 {
		state := ownershipHandoff.worker.state
		if ownershipHandoff.main.state != ownershipIdle || (state != ownershipSending && state != ownershipReceiving && state != ownershipMatched) {
			ownershipFatal()
		}
		ownershipWaitCancel(state)
		ownershipHandoff.worker.state = ownershipCancelled
		if state != ownershipMatched {
			ownershipReady(&ownershipWorkerG)
		} else if atomic.Load(ownershipStatus(&ownershipWorkerG)) != _Grunnable {
			ownershipFatal()
		}
		if ownershipTake() != &ownershipWorkerG {
			ownershipFatal()
		}
		ownershipDispatch(&ownershipWorkerG)
		if atomic.Load(ownershipStatus(&ownershipWorkerG)) != _Gdead || ownershipHandoff.worker.state != ownershipCancelled {
			ownershipFatal()
		}
		ownershipStackFree(&ownershipWorkerG)
	}
	n := &ownershipNativeWait
	if ownershipTake() != nil || ownershipHandoff.main.payload != nil || ownershipHandoff.worker.payload != nil ||
		!ownershipWaitLinks(&n.channel.channel.sendq, nil, nil) || !ownershipWaitLinks(&n.channel.channel.recvq, nil, nil) ||
		!ownershipWaitNodeOK(&n.main.link, nil) || !ownershipWaitNodeOK(&n.worker.link, nil) ||
		n.main.link.next != nil || n.main.link.prev != nil || n.worker.link.next != nil || n.worker.link.prev != nil {
		ownershipFatal()
	}
	ownershipHandoff = ownershipChannel{}
	ownershipStackFree(&ownershipMainG)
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

// The two mailboxes hold data and cancellation state. The native channel
// queues hold the corresponding waiters, one static sudog per goroutine.
type ownershipWaitState struct {
	channel      ownershipNativeChannel
	main, worker ownershipWaitNode
}

var ownershipNativeWait ownershipWaitState

// Validate the links before passing a queue to the upstream method. A
// checked handoff has at most two waiters. Only dereference known nodes.
func ownershipWaitLinks(q *waitq, first, last *sudog) bool {
	if q.first != first || q.last != last {
		return false
	}
	if first == nil || last == nil {
		return first == last
	}
	if first.prev != nil || last.next != nil {
		return false
	}
	return first == last || first.next == last && last.prev == first
}

// No user value or stack address is stored in a sudog. Only the two static
// G descriptors may occupy its g field while it is linked.
func ownershipWaitNodeOK(n *sudog, gp *g) bool {
	return n.g == gp && !n.isSelect && n.elem.vp == nil && n.elem.vu == 0 && n.c.vp == nil && n.c.vu == 0
}

// ownershipWaitMatch returns the mailbox and G of the waiter removed from the
// opposite queue. If there is no peer, it registers the caller.
//
//go:noinline
//go:nosplit
//go:nowritebarrierrec
func ownershipWaitMatch(own *ownershipMailbox, sending bool) (*ownershipMailbox, *g) {
	n := &ownershipNativeWait
	self, other := &n.main, &n.worker
	gp, otherG := &ownershipMainG, &ownershipWorkerG
	peer := &ownershipHandoff.worker
	if own == &ownershipHandoff.worker {
		self, other = other, self
		gp, otherG = otherG, gp
		peer = &ownershipHandoff.main
	} else if own != &ownershipHandoff.main {
		ownershipFatal()
	}
	if getg() != gp || !ownershipWaitNodeOK(&self.link, nil) || self.link.next != nil || self.link.prev != nil {
		ownershipFatal()
	}
	var opposite, same *sudog
	switch peer.state {
	case ownershipSending, ownershipReceiving:
		if !ownershipWaitNodeOK(&other.link, otherG) {
			ownershipFatal()
		}
		if sending == (peer.state == ownershipSending) {
			same = &other.link
		} else {
			opposite = &other.link
		}
	case ownershipIdle, ownershipMatched:
		if !ownershipWaitNodeOK(&other.link, nil) || other.link.next != nil || other.link.prev != nil {
			ownershipFatal()
		}
	default:
		ownershipFatal()
	}
	match := ownershipWaitQueue(&n.channel, !sending)
	block := ownershipWaitQueue(&n.channel, sending)
	if !ownershipWaitLinks(match, opposite, opposite) || !ownershipWaitLinks(block, same, same) {
		ownershipFatal()
	}
	if match.first != nil {
		sg := ownershipWaitTake(&n.channel, !sending)
		if sg != opposite || !ownershipWaitLinks(match, nil, nil) {
			ownershipFatal()
		}
		waiter := sg.g
		setGNoWB(&sg.g, nil)
		return peer, waiter
	}
	setGNoWB(&self.link.g, gp)
	ownershipWaitPut(&n.channel, sending, self)
	first := &self.link
	if same != nil {
		first = same
	}
	if !ownershipWaitLinks(block, first, &self.link) {
		ownershipFatal()
	}
	return nil, nil
}

// A matched worker was unlinked by its peer. An unmatched worker has to
// leave the native queue before cancellation can reclaim its payload.
//
//go:noinline
//go:nosplit
//go:nowritebarrierrec
func ownershipWaitCancel(state uint8) {
	n := &ownershipNativeWait
	send := state == ownershipSending
	q := ownershipWaitQueue(&n.channel, send)
	if !ownershipWaitLinks(ownershipWaitQueue(&n.channel, !send), nil, nil) {
		ownershipFatal()
	}
	if state == ownershipMatched {
		if !ownershipWaitLinks(q, nil, nil) || !ownershipWaitNodeOK(&n.worker.link, nil) {
			ownershipFatal()
		}
		return
	}
	w := &n.worker
	if state != ownershipReceiving && !send || !ownershipWaitNodeOK(&w.link, &ownershipWorkerG) ||
		!ownershipWaitLinks(q, &w.link, &w.link) {
		ownershipFatal()
	}
	ownershipWaitRemove(&n.channel, send, w)
	if !ownershipWaitLinks(q, nil, nil) || w.link.prev != nil || w.link.next != nil {
		ownershipFatal()
	}
	setGNoWB(&w.link.g, nil)
}
