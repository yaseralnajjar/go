// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"unsafe"
)

// A single mailbox pointer carries the entire ownership obligation.
// A nil slice needs a descriptor too. Only a closed channel or an
// interrupted receive may return a nil descriptor. Keep the actual
// allocation size since growth can reserve more than cap*width bytes.
type ownershipSliceMessage struct {
	array            *notInHeap
	length, capacity int
	bytes            uintptr
}

//go:nosplit
//go:noinline
func ownershipCheckSliceChannel(channel unsafe.Pointer, width uintptr) {
	_, slot := ownershipFindChannel(channel)
	if slot == nil || width == 0 || width > 128 || slot.state.elemBytes != ownershipabi.SliceMessage+width {
		ownershipFatal()
	}
}

//go:nosplit
//go:noinline
func ownershipOpenMessage(payload *notInHeap, storage *ownershipSliceStorage) slice {
	msg := (*ownershipSliceMessage)(unsafe.Pointer(payload))
	s := slice{unsafe.Pointer(msg.array), msg.length, msg.capacity}
	if msg.bytes != 0 {
		*storage = ownershipSliceStorage{msg.array, msg.bytes}
	}
	ownershipFree(unsafe.Pointer(msg), unsafe.Sizeof(*msg))
	return s
}

// A pending offer borrows the backing array. The descriptor itself
// belongs to the selection until a match moves it to the receiver.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipOfferSlice(channel unsafe.Pointer, s slice, storage *ownershipSliceStorage, width uintptr) *notInHeap {
	ownershipCheckSliceChannel(channel, width)
	if uint(s.len) > uint(s.cap) {
		ownershipFatal()
	}
	if s.cap == 0 {
		if storage.base != nil || storage.bytes != 0 || s.array != nil && s.array != unsafe.Pointer(&zerobase) {
			ownershipFatal()
		}
	} else if storage.base == nil || unsafe.Pointer(storage.base) != s.array || storage.bytes < ownershipSliceSize(s.cap, width) {
		ownershipFatal()
	}
	msg := (*ownershipSliceMessage)(ownershipAlloc(unsafe.Sizeof(ownershipSliceMessage{})))
	*msg = ownershipSliceMessage{(*notInHeap)(s.array), s.len, s.cap, storage.bytes}
	return (*notInHeap)(unsafe.Pointer(msg))
}

// Transfer to the exchange before parking. On an unmatched cancellation
// the mailbox returns the descriptor. After a match the receiver may
// already have released it, so the sender never reads the old pointer.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSendSlice(channel unsafe.Pointer, s slice, storage *ownershipSliceStorage, width uintptr) bool {
	var payload *notInHeap
	if ownershipBatchActive && getg() != &ownershipMainG {
		payload = ownershipOfferSlice(channel, s, storage, width)
		if _, _, ok := ownershipTryBuffer(channel, 0, payload, true, true); ok {
			*storage = ownershipSliceStorage{}
			return false
		}
	}
	own := ownershipCaller(channel, true)
	// A registered send already passed its descriptor to the peer.
	// It may have freed the array before this goroutine resumed.
	if own.state != ownershipSelectedSend && payload == nil {
		payload = ownershipOfferSlice(channel, s, storage, width)
	}
	*storage = ownershipSliceStorage{}
	rest, cancelled := ownershipExchangePointerCore(own, payload, true, false)
	if rest != nil {
		if !cancelled {
			ownershipFatal()
		}
		ownershipOpenMessage(rest, storage)
	}
	return cancelled
}

// Install a delivered allocation before exposing its header. A cancelled
// receiver can still have a matched message. Its normal frame cleanup
// must see the allocation even though user code will never read it.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipReceiveSlice(channel unsafe.Pointer, storage *ownershipSliceStorage, width uintptr, cancelled, received *bool) slice {
	ownershipCheckSliceChannel(channel, width)
	if storage.base != nil || storage.bytes != 0 {
		ownershipFatal()
	}
	payload, stop := ownershipDrainPointer(channel)
	// A nil slice arrives in a non-nil descriptor. Only a drained
	// channel or an interrupted wait can return no descriptor.
	*cancelled, *received = stop, payload != nil
	if payload == nil {
		return slice{}
	}
	return ownershipOpenMessage(payload, storage)
}
