// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"internal/runtime/sys"
	"unsafe"
)

// Each suspended select owns one record, even when a channel
// occurs on both sides. No pointer into the suspended stack is retained.
// Queue membership publishes all cases at once. The primary M owns the
// records from the first readiness probe until completion or shutdown.
// The record lives in static storage or in the worker block that
// contains its owner. It is never allocated on the Go heap.
type ownershipSelection struct {
	_     sys.NotInHeap
	links ownershipSelectorQueue
	// Store channel identities per arm. The size and reset cost of a
	// selection are independent of the number of program channels.
	channels   [ownershipabi.MaxSelectCases]uint32
	send, recv uint64
	values     [ownershipabi.MaxSelectCases]uint64
	// Offers borrow from suspended frames. Exactly one can move,
	// and only after the scheduler removes the entire selection.
	offers   [ownershipabi.MaxSelectCases]*notInHeap
	offered  uint64 // borrowed pointer slots, withdrawn at claim
	messages uint64 // owned descriptors, retired by the waiting G
	winner   int
	queued   bool
	sending  bool
}

// An intrusive FIFO contains only parked selectors. ID zero is the
// sentinel, workers use their launch IDs, and main uses the final ID.
// Keep both links with the parked selection so growing the set of
// workers cannot change the queue or invalidate a pending offer.
const (
	ownershipMainSelector = ownershipabi.MaxWorkerID + 1
	ownershipCaseMask     = ownershipabi.MaxSelectCases - 1
)

type ownershipSelectorQueue struct {
	next, prev uint32
}

//go:nosplit
//go:noinline
func ownershipSelectorLinks(id uint32) *ownershipSelectorQueue {
	switch id {
	case 0:
		return &ownershipHandoff.selectors
	case ownershipMainSelector:
		return &ownershipHandoff.mainSelect.links
	}
	s := ownershipWorkerAt(uint64(id) - 1).selection
	if s == nil {
		ownershipFatal()
	}
	return &s.links
}

// Count cases, including duplicates, so a transfer can rule out
// selectors without scanning other channels' waiters. Only the scheduler
// publishes or withdraws a selection. No transfer can observe a partial
// update. A worker or main can publish at most one full mask.
//
//go:nosplit
//go:noinline
func ownershipIndexSelect(s *ownershipSelection, queued bool) {
	if s.queued == queued || s.send&s.recv != 0 {
		ownershipFatal()
	}
	for arms := s.send | s.recv; arms != 0; arms &= arms - 1 {
		i := uint(sys.TrailingZeros64(arms)) & ownershipCaseMask
		h := &ownershipChannelAt(s.channels[i]).state
		if queued {
			h.selectArms++
		} else {
			h.selectArms--
		}
		// Underflow also exceeds this bound.
		if h.selectArms > (ownershipabi.MaxWorkerID+1)*ownershipabi.MaxSelectCases {
			ownershipFatal()
		}
	}
	s.queued = queued
}

//go:nosplit
//go:noinline
func ownershipSelectPut(id uint32, s *ownershipSelection) {
	q := &ownershipHandoff.selectors
	tail := q.prev
	last, node := ownershipSelectorLinks(tail), ownershipSelectorLinks(id)
	if id == 0 || id > ownershipMainSelector || tail == id || node != &s.links || last.next != 0 || node.prev != 0 || node.next != 0 {
		ownershipFatal()
	}
	node.prev = tail
	last.next, q.prev = id, id
	ownershipIndexSelect(s, true)
}

//go:nosplit
//go:noinline
func ownershipUnselect(id uint32, s *ownershipSelection) {
	node := ownershipSelectorLinks(id)
	left, right := ownershipSelectorLinks(node.prev), ownershipSelectorLinks(node.next)
	if id == 0 || id > ownershipMainSelector || node != &s.links || left.next != id || right.prev != id {
		ownershipFatal()
	}
	left.next, right.prev = node.next, node.prev
	node.prev, node.next = 0, 0
	ownershipIndexSelect(s, false)
}

//go:nosplit
//go:noinline
func ownershipSelectionSlot() (*ownershipSelection, *ownershipMailbox) {
	h := &ownershipHandoff
	gp := getg()
	if gp == &ownershipMainG {
		return &h.mainSelect, &h.main
	}
	worker := ownershipWorkerAt(gp.goid - 1)
	if gp.goid == 0 || gp.goid > ownershipabi.MaxWorkerID || gp != &worker.g {
		ownershipFatal()
	}
	if worker.selection == nil {
		worker.selection = ownershipSelectionAt(gp.goid - 1)
	}
	return worker.selection, &worker.box
}

// Register is called only after all probes failed. Arguments are saved
// scalars or stable owner slots. The compiler emits no intervening user code or park.
//
//go:nosplit
//go:noinline
func ownershipRegister(channel unsafe.Pointer, index int, sending bool, value uint64, payload *notInHeap) {
	i, slot := ownershipLookupChannel(channel)
	s, own := ownershipSelectionSlot()
	if own.state != ownershipIdle || s.queued || uint(index) >= ownershipabi.MaxSelectCases ||
		(sending && slot.state.elemBytes != 0) != (payload != nil) {
		ownershipFatal()
	}
	bit := uint64(1) << uint(index)
	if (s.send|s.recv)&bit != 0 {
		ownershipFatal()
	}
	s.channels[index&ownershipCaseMask] = i
	if sending {
		if payload != nil {
			s.offers[index&ownershipCaseMask] = payload
			if slot.state.elemBytes >= ownershipabi.SliceMessage {
				s.messages |= bit
			} else {
				s.offered |= bit
			}
		} else {
			s.values[index&ownershipCaseMask] = value
		}
		s.send |= bit
	} else {
		s.recv |= bit
	}
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipAwait() (int, bool) {
	h := &ownershipHandoff
	s, own := ownershipSelectionSlot()
	id := uint32(getg().goid)
	if own == &h.main {
		id = ownershipMainSelector
	}
	if own.state != ownershipIdle || s.queued {
		ownershipFatal()
	}
	ownershipSelectPut(id, s)
	own.state = ownershipSelecting
	ownershipPark(_Grunnable)
	withdraw := own.state == ownershipCancelled && s.queued
	if withdraw {
		ownershipUnselect(id, s)
		s.clearOffers()
	}
	// Only the waiting G may free descriptors. A match removed
	// the winner before the receiver could consume its array.
	for s.messages != 0 {
		i := uint(sys.TrailingZeros64(s.messages)) & ownershipCaseMask
		ownershipFree(unsafe.Pointer(s.offers[i]), unsafe.Sizeof(ownershipSliceMessage{}))
		s.offers[i] = nil
		s.messages &= s.messages - 1
	}
	if own.state == ownershipCancelled {
		if withdraw || ownershipChannelAt(own.channel).state.elemBytes == 0 {
			return 0, true
		}
		// A match has already transferred ownership. Run only the
		// winning exchange to set its drop slot before cancellation.
		own.stopping = true
	} else if own.state != ownershipMatched || s.queued {
		ownershipFatal()
	}
	// The selected arm consumes the saved exchange through the usual
	// receive/send lowering. It must not touch the queue a second time.
	own.state = ownershipSelectedRecv
	if s.sending {
		own.state = ownershipSelectedSend
	}
	s.recv, s.send = 0, 0
	return s.winner, false
}

//go:nosplit
func (s *ownershipSelection) clearOffers() {
	for s.offered != 0 {
		i := uint(sys.TrailingZeros64(s.offered)) & ownershipCaseMask
		s.offers[i] = nil
		s.offered &= s.offered - 1
	}
}

// Find the oldest parked select offering an opposite operation. A
// readiness query only observes the registration. A match first withdraws
// every losing arm by unlinking one record, then hands the mailbox to the
// normal FIFO exchange or close path. The caller publishes the wakeup.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSelectPeer(channel uint32, sending, claim bool) (*ownershipMailbox, *g) {
	if ownershipChannelAt(channel).state.selectArms == 0 {
		return nil, nil
	}
	h := &ownershipHandoff
	q := &h.selectors
	for id := q.next; id != 0; id = ownershipSelectorLinks(id).next {
		s, peer, waiter := &h.mainSelect, &h.main, &ownershipMainG
		if id != ownershipMainSelector {
			worker := ownershipWorkerAt(uint64(id) - 1)
			s, peer, waiter = worker.selection, &worker.box, &worker.g
		}
		if id > ownershipMainSelector || s == nil || !s.queued || peer.state != ownershipSelecting || waiter == getg() {
			ownershipFatal()
		}
		candidates := s.recv
		if !sending {
			candidates = s.send
		}
		// Repeated channels are distinct choices. Keep the original
		// bit positions so the chosen arm still indexes its own offer.
		var cases uint64
		for candidates != 0 {
			i := uint(sys.TrailingZeros64(candidates)) & ownershipCaseMask
			if s.channels[i] == channel {
				cases |= 1 << i
			}
			candidates &= candidates - 1
		}
		if cases == 0 {
			continue
		}
		if claim {
			ownershipUnselect(id, s)
			s.sending = !sending
			s.winner = ownershipChoose(cases)
			peer.channel = channel
			if !sending {
				winner := s.winner & ownershipCaseMask
				if ownershipChannelAt(channel).state.elemBytes != 0 {
					peer.payload = s.offers[winner]
					s.offers[winner] = nil
					s.messages &^= 1 << winner
					if peer.payload == nil {
						ownershipFatal()
					}
				} else {
					peer.word = s.values[winner]
				}
			}
			// No dangling pointer offers may remain after a peer
			// takes ownership, including duplicates of the winner.
			s.clearOffers()
		}
		return peer, waiter
	}
	return nil, nil
}
