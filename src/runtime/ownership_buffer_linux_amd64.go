// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"unsafe"
)

var _ [ownershipabi.MailboxBytes]byte = [unsafe.Sizeof(ownershipMailbox{})]byte{}

// Each channel has one owner, the scheduler. Only its primary M can
// reserve slots. An exchange finishes before it can switch goroutines.
//
//go:nosplit
//go:noinline
func ownershipBufferInit(ch *ownershipChannel, capacity, elemBytes uintptr) {
	if ch.initialized || ch.ring != nil || ch.count != 0 || ch.head != 0 || capacity > ownershipabi.MaxBuffered {
		ownershipFatal()
	}
	if capacity > uintptr(len(ch.buffer)) {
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
	if capacity <= uintptr(len(ch.buffer)) {
		return &ch.buffer[index&ownershipBufferMask]
	}
	if ch.ring == nil {
		ownershipFatal()
	}
	return (*ownershipMailbox)(unsafe.Add(unsafe.Pointer(ch.ring), index*ownershipabi.MailboxBytes))
}

// All waiters have detached. Drop the remaining payloads in FIFO order
// before releasing the storage containing their only owning pointers.
//
//go:nosplit
//go:noinline
func ownershipBufferRelease(ch *ownershipChannel) {
	if !ch.initialized || ch.capacity > ownershipabi.MaxBuffered || ch.count > ch.capacity ||
		(ch.ring != nil) != (ch.capacity > uintptr(len(ch.buffer))) {
		ownershipFatal()
	}
	for ch.elemBytes != 0 && ch.count != 0 {
		msg := ownershipBufferSlot(ch, ownershipDequeue)
		ownershipFree(unsafe.Pointer(msg.payload), ch.elemBytes)
		msg.payload = nil
	}
	if ch.ring != nil {
		ownershipFree(unsafe.Pointer(ch.ring), ch.capacity*ownershipabi.MailboxBytes)
		ch.ring = nil
	}
	ch.head, ch.count, ch.capacity = 0, 0, 0
	ch.initialized, ch.closed = false, false
}
