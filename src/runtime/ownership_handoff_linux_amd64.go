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

// g0 has exclusive access to this P's local run queue. No syscall,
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
	result, cancelled := ownershipExchangeCore(&ownershipHandoff.main.ownershipWait, &ownershipHandoff.worker.ownershipWait, value, sending)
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
	return ownershipExchangeCore(&ownershipHandoff.worker.ownershipWait, &ownershipHandoff.main.ownershipWait, value, sending)
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangeCore(own, peer *ownershipWait, value uint64, sending bool) (uint64, bool) {
	if own.state != ownershipIdle {
		ownershipFatal()
	}
	if sending && peer.state == ownershipReceiving {
		peer.word = value
		peer.state = ownershipMatched
		return 0, false
	}
	if !sending && peer.state == ownershipSending {
		peer.state = ownershipMatched
		return peer.word, false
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
	*own = ownershipWait{}
	return result, false
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangePointer(channel unsafe.Pointer, value *notInHeap, sending bool) *notInHeap {
	if getg() != &ownershipMainG || channel != unsafe.Pointer(&ownershipHandoff) {
		ownershipFatal()
	}
	result, cancelled := ownershipExchangePointerCore(&ownershipHandoff.main, &ownershipHandoff.worker, value, sending)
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
	return ownershipExchangePointerCore(&ownershipHandoff.worker, &ownershipHandoff.main, value, sending)
}

// Transfer each payload by taking and clearing the same slot. A matched
// sender can still be suspended while its receiver has already freed or
// forwarded the object. Its mailbox must then hold nil.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipExchangePointerCore(own, peer *ownershipMailbox, value *notInHeap, sending bool) (*notInHeap, bool) {
	if own.state != ownershipIdle || own.payload != nil || sending != (value != nil) {
		ownershipFatal()
	}
	if sending && peer.state == ownershipReceiving {
		if peer.payload != nil {
			ownershipFatal()
		}
		peer.payload, peer.state = value, ownershipMatched
		return nil, false
	}
	if !sending && peer.state == ownershipSending {
		result := peer.payload
		if result == nil {
			ownershipFatal()
		}
		peer.payload, peer.state = nil, ownershipMatched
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
	if q.size != 0 || q.head != 0 || q.tail != 0 || ownershipP.runqtail != tail+1 ||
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
		peer := &ownershipMainG
		own, wait := &ownershipHandoff.worker, &ownershipHandoff.main
		if gp == &ownershipMainG {
			peer = &ownershipWorkerG
			own, wait = wait, own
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
		if wait.state == ownershipMatched {
			if atomic.Load(ownershipStatus(peer)) != _Gwaiting {
				ownershipFatal()
			}
			atomic.Store(ownershipStatus(peer), _Grunnable)
			ownershipPublish(peer)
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
		ownershipHandoff.worker.state = ownershipCancelled
		status := atomic.Load(ownershipStatus(&ownershipWorkerG))
		if status == _Gwaiting {
			atomic.Store(ownershipStatus(&ownershipWorkerG), _Grunnable)
			ownershipPublish(&ownershipWorkerG)
		} else if status != _Grunnable {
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
	if ownershipTake() != nil || ownershipHandoff.main.payload != nil || ownershipHandoff.worker.payload != nil {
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

//go:nosplit
//go:noinline
func ownershipWaitPut(c *ownershipNativeChannel, send bool, s *ownershipWaitNode) {
	ownershipWaitQueue(c, send).enqueue(&s.link)
}

//go:nosplit
//go:noinline
func ownershipWaitTake(c *ownershipNativeChannel, send bool) *sudog {
	return ownershipWaitQueue(c, send).dequeue()
}

//go:nosplit
//go:noinline
func ownershipWaitRemove(c *ownershipNativeChannel, send bool, s *ownershipWaitNode) {
	ownershipWaitQueue(c, send).dequeueSudoG(&s.link)
}
