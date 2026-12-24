// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"internal/runtime/atomic"
	"internal/runtime/sys"
	"unsafe"
)

var _ [ownershipabi.MailboxBytes]byte = [unsafe.Sizeof(ownershipMailbox{})]byte{}

// Keep the fast path for the first few channels without reserving
// an entire inline queue per possible handle. These slots belong to
// the scheduler for the duration of the process.
type ownershipInlineQueue struct {
	_     sys.NotInHeap
	slots [ownershipabi.InlineBuffered]ownershipMailbox
}

// Only the scheduler may initialize or release a buffer. Its address
// and capacity are fixed before the first worker can observe it.
//
//go:nosplit
//go:noinline
func ownershipBufferInit(ch *ownershipChannel, capacity, elemBytes uintptr, inline *ownershipInlineQueue) {
	if ch.initialized || ch.busy != 0 || ch.selectArms != 0 || ch.inline != nil || ch.ring != nil || ch.count != 0 || ch.head != 0 || capacity > ownershipabi.MaxBuffered {
		ownershipFatal()
	}
	if capacity != 0 && inline != nil && capacity <= ownershipabi.InlineBuffered {
		ch.inline = inline
	} else if capacity != 0 {
		ch.ring = (*notInHeap)(ownershipAlloc(capacity * ownershipabi.MailboxBytes))
	}
	ch.capacity, ch.elemBytes = capacity, elemBytes
	ch.initialized = true
}

type ownershipBufferOp uint8

const (
	ownershipEnqueue ownershipBufferOp = iota
	ownershipDequeue
	ownershipRotate // replace the oldest message with a blocked send
)

// Commit the queue transition and return the slot being transferred.
// At most one wrap is possible. The allocation bound guarantees that
// adding two indices and scaling the final offset both fit in uintptr.
//
//go:nosplit
//go:noinline
func ownershipBufferSlot(ch *ownershipChannel, op ownershipBufferOp) *ownershipMailbox {
	capacity, index := ch.capacity, ch.head
	if !ch.initialized || capacity > ownershipabi.MaxBuffered || index >= capacity || ch.count > capacity {
		ownershipFatal()
	}
	switch op {
	case ownershipEnqueue:
		if ch.count == capacity {
			ownershipFatal()
		}
		index += ch.count
		if index >= capacity {
			index -= capacity
		}
		ch.count++
	case ownershipDequeue, ownershipRotate:
		if ch.count == 0 || op == ownershipRotate && ch.count != capacity {
			ownershipFatal()
		}
		ch.head++
		if ch.head == capacity {
			ch.head = 0
		}
		if op == ownershipDequeue {
			ch.count--
		}
	default:
		ownershipFatal()
	}
	if ch.inline != nil {
		return &ch.inline.slots[index&ownershipBufferMask]
	}
	if ch.ring == nil {
		ownershipFatal()
	}
	return (*ownershipMailbox)(unsafe.Add(unsafe.Pointer(ch.ring), index*ownershipabi.MailboxBytes))
}

// Close prevents further sends. Once the last message has moved to
// the receiver, the scheduler can release the ring even if another
// goroutine still holds the channel. Keep capacity and closed state
// available to cap, len, select and subsequent receives.
//
//go:nosplit
//go:noinline
func ownershipRetireRing(ch *ownershipChannel) {
	if !ch.initialized || !ch.closed || ch.count != 0 || ch.busy != 0 ||
		ch.inline != nil || ch.ring == nil || ch.capacity == 0 || ch.capacity > ownershipabi.MaxBuffered {
		ownershipFatal()
	}
	ownershipFree(unsafe.Pointer(ch.ring), ch.capacity*ownershipabi.MailboxBytes)
	ch.ring = nil
	ch.head = 0
}

// All waiters have detached. Drop the remaining payloads in FIFO order
// before releasing the storage containing their only owning pointers.
//
//go:nosplit
//go:noinline
func ownershipBufferRelease(ch *ownershipChannel) {
	// Inline storage lives in the scheduler. Only an allocated ring
	// disappears when a closed channel drains.
	needsRing := ch.inline == nil && ch.capacity != 0 && (!ch.closed || ch.count != 0)
	if !ch.initialized || ch.busy != 0 || ch.selectArms != 0 || ch.capacity > ownershipabi.MaxBuffered || ch.count > ch.capacity ||
		ch.inline != nil && (ch.capacity == 0 || ch.capacity > ownershipabi.InlineBuffered) ||
		(ch.ring != nil) != needsRing {
		ownershipFatal()
	}
	for ch.elemBytes != 0 && ch.count != 0 {
		msg := ownershipBufferSlot(ch, ownershipDequeue)
		if ch.elemBytes >= ownershipabi.SliceMessage {
			// Keep both releases in the scheduler's existing stack frame.
			m := (*ownershipSliceMessage)(unsafe.Pointer(msg.payload))
			if m.storage.bytes != 0 {
				ownershipFree(unsafe.Pointer(m.storage.base), m.storage.bytes)
			}
			ownershipFree(unsafe.Pointer(m), unsafe.Sizeof(*m))
		} else {
			ownershipFree(unsafe.Pointer(msg.payload), ch.elemBytes)
		}
		msg.payload = nil
	}
	if ch.ring != nil {
		ownershipFree(unsafe.Pointer(ch.ring), ch.capacity*ownershipabi.MailboxBytes)
		ch.ring = nil
	}
	ch.inline = nil
	ch.head, ch.count, ch.capacity = 0, 0, 0
	ch.initialized, ch.closed = false, false
}

// While a batch runs, all wait queues, selectors and close states
// are frozen. Leave the exchange to the scheduler if a waiter might
// have priority, including a sender waiting to refill a full buffer.
// A parked selector on another channel cannot contend for this ring.
// No worker can register a new waiter until after the batch joins.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipTryBuffer(channel unsafe.Pointer, word uint64, payload *notInHeap, sending, pointer bool) (uint64, *notInHeap, bool) {
	_, slot := ownershipFindChannel(channel)
	if slot == nil || pointer != (slot.state.elemBytes != 0) || (sending && pointer) != (payload != nil) {
		ownershipFatal()
	}
	h, q := &slot.state, &slot.native.channel
	if h.capacity == 0 || h.closed || h.selectArms != 0 || q.sendq.first != nil || q.recvq.first != nil {
		return 0, nil, false
	}
	return ownershipTransfer(h, word, payload, sending)
}

// Use the same claim as a transfer, so len observes either the
// previous count or the committed message. On contention the caller
// joins the scheduler instead of spinning on a helper thread.
//
//go:nosplit
//go:noinline
func ownershipTryCount(h *ownershipChannel) (int, bool) {
	if !atomic.Cas(&h.busy, 0, 1) {
		return 0, false
	}
	n := int(h.count)
	atomic.Store(&h.busy, 0)
	return n, true
}

// Claim the ring for one immediate transfer. Contention and a full or
// empty ring leave the message with its original owner. Never spin or
// switch stacks while holding the ring. Publishing the new indices and
// payload together orders this transfer with the next successful claim.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipTransfer(h *ownershipChannel, word uint64, payload *notInHeap, sending bool) (uint64, *notInHeap, bool) {
	if !atomic.Cas(&h.busy, 0, 1) {
		return 0, nil, false
	}
	ok := h.count != 0
	op := ownershipDequeue
	if sending {
		ok = h.count < h.capacity
		op = ownershipEnqueue
	}
	if ok {
		m := ownershipBufferSlot(h, op)
		if (h.elemBytes != 0 && !sending) != (m.payload != nil) {
			ownershipFatal()
		}
		if sending {
			m.word, m.payload = word, payload
			word, payload = 0, nil
		} else {
			word, payload = m.word, m.payload
			m.word, m.payload = 0, nil
		}
	}
	atomic.Store(&h.busy, 0)
	return word, payload, ok
}
