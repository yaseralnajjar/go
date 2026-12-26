// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"unsafe"
)

// The compiler assigns a dense slot to every shared channel in main.
// Bind the entire table before publishing the first handle. Neither the
// handle nor the address of a wait queue can change across worker joins.
type ownershipChannelSlot struct {
	_      notInHeap
	state  ownershipChannel
	native ownershipNativeChannel
	signal ownershipSignal
}

// Handles point to the first field in a slot.
var _ [0]byte = [unsafe.Offsetof(ownershipChannelSlot{}.state)]byte{}

const ownershipChannelBytes = unsafe.Sizeof(ownershipChannelSlot{})

// Even the largest representable table fits the checked allocation limit.
const _ = uint64(1<<48 - ownershipabi.MaxChannels*ownershipChannelBytes)

type ownershipChannelTable struct {
	base   *ownershipChannelSlot
	count  uintptr
	inline [ownershipabi.InlineChannels]ownershipChannelSlot
}

var ownershipChannels ownershipChannelTable

//go:nosplit
//go:noinline
func ownershipReserveChannels(count uintptr) {
	t := &ownershipChannels
	if count == 0 || count > ownershipabi.MaxChannels || t.base != nil || t.count != 0 {
		ownershipFatal()
	}
	if count <= uintptr(len(t.inline)) {
		t.base = &t.inline[0]
	} else {
		t.base = (*ownershipChannelSlot)(ownershipAlloc(count * ownershipChannelBytes))
	}
	t.count = count
}

//go:nosplit
func ownershipChannelAt(index uint32) *ownershipChannelSlot {
	t := &ownershipChannels
	if uintptr(index) >= t.count {
		ownershipFatal()
	}
	return (*ownershipChannelSlot)(unsafe.Add(unsafe.Pointer(t.base), uintptr(index)*ownershipChannelBytes))
}

// Check membership, alignment and initialization before reading a
// handle. Subtraction also puts addresses below the base out of range.
//
//go:nosplit
func ownershipFindChannel(channel unsafe.Pointer) (uint32, *ownershipChannelSlot) {
	t := &ownershipChannels
	offset := uintptr(channel) - uintptr(unsafe.Pointer(t.base))
	index := offset / ownershipChannelBytes
	if index >= t.count || offset != index*ownershipChannelBytes {
		return 0, nil
	}
	// A handle points to the first field. Reuse this address after
	// validating it instead of recomputing the slot from the index.
	slot := (*ownershipChannelSlot)(channel)
	if !slot.state.initialized {
		return 0, nil
	}
	return uint32(index), slot
}

// All Gs are detached. A slot can still own buffered messages, or it
// may never have been initialized because main returned early.
//
//go:nosplit
//go:noinline
func ownershipReleaseChannels() {
	t := &ownershipChannels
	for index := range t.count {
		slot := ownershipChannelAt(uint32(index))
		if !slot.state.initialized {
			continue
		}
		q := &slot.native.channel
		if !ownershipWaitLinks(&q.sendq, nil, nil) || !ownershipWaitLinks(&q.recvq, nil, nil) {
			ownershipFatal()
		}
		ownershipBufferRelease(&slot.state)
	}
	if t.count > uintptr(len(t.inline)) {
		ownershipFree(unsafe.Pointer(t.base), t.count*ownershipChannelBytes)
	}
	t.base, t.count = nil, 0
}
