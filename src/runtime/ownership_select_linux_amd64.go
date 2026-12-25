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
// Queue membership publishes all cases at once. The P owns the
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
	timed      uint64 // cases tied for the earliest deadline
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
	s, own := ownershipSelectionSlot()
	if own.state != ownershipIdle || s.queued || uint(index) >= ownershipabi.MaxSelectCases {
		ownershipFatal()
	}
	bit := uint64(1) << uint(index)
	if (s.send|s.recv|s.timed)&bit != 0 {
		ownershipFatal()
	}
	// A derived Done case has one ordinal but two wake sources. The
	// channel and timer masks may overlap for such a receive. A match
	// still withdraws the entire selection before waking its owner.
	if !sending && value != 0 && value != ownershipTimerOff {
		if s.timed == 0 || value < own.word {
			own.word, s.timed = value, bit
		} else if value == own.word {
			s.timed |= bit
		}
	}
	if channel == nil {
		if sending || payload != nil || value == 0 {
			ownershipFatal()
		}
		return
	}
	i, slot := ownershipLookupChannel(channel)
	if (sending && slot.state.elemBytes != 0) != (payload != nil) {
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
		// Ordinary receives always store zero, including on slot reuse.
		if value != 0 && (slot.state.capacity != 0 || slot.state.elemBytes != 0) {
			ownershipFatal()
		}
		s.values[index&ownershipCaseMask] = value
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
	if s.timed != 0 {
		timer := id + 1
		if id == ownershipMainSelector {
			timer = 1
		}
		ownershipSetTimer(timer, own)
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
	if s.timed != 0 {
		// Expiry unlinked the selector without transferring a value.
		// Shutdown discards the heap before cancelling queued waiters.
		if own.state == ownershipCancelled {
			return 0, true
		}
		if own.state != ownershipMatched || s.queued || s.timed&(1<<uint(s.winner)) == 0 {
			ownershipFatal()
		}
		own.ownershipWait = ownershipWait{}
		s.timed, s.send, s.recv = 0, 0, 0
		return s.winner, false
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
	// Closing the shared parent delivers no payload. As on expiry,
	// the selected Done case needs no further channel operation.
	if !s.sending && s.values[s.winner&ownershipCaseMask] != 0 {
		if !own.closed || own.stopping {
			ownershipFatal()
		}
		own.ownershipWait = ownershipWait{}
		s.recv, s.send = 0, 0
		return s.winner, false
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

// A match is valid only on the scheduler thread, until the next queue
// change. Keep the search frame off the timer withdrawal path.
type ownershipMatch struct {
	selection *ownershipSelection
	peer      *ownershipMailbox
	waiter    *g
	cases     uint64
	id        uint32
}

// Find the oldest parked select offering an opposite operation.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipFindSelector(channel uint32, sending bool) (match ownershipMatch) {
	if ownershipChannelAt(channel).state.selectArms == 0 {
		return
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
		if cases != 0 {
			match.selection, match.peer, match.waiter = s, peer, waiter
			match.cases, match.id = cases, id
			return
		}
	}
	return
}

// A probe only observes the registration. A claim withdraws all
// competing offers before the exchange can publish the wakeup.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSelectPeer(channel uint32, sending, claim bool) (*ownershipMailbox, *g) {
	match := ownershipFindSelector(channel, sending)
	if !claim || match.peer == nil {
		return match.peer, match.waiter
	}
	peer := match.peer
	ownershipUnselect(match.id, match.selection)
	if match.selection.timed != 0 {
		ownershipPopTimer(peer)
		match.selection.timed, peer.word = 0, 0
	}
	ownershipClaimSelection(&match, channel, sending)
	return peer, match.waiter
}

// All other arms have been withdrawn. Publish only the winner and
// leave losing slice descriptors for their original frame to release.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipClaimSelection(match *ownershipMatch, channel uint32, sending bool) {
	s, peer := match.selection, match.peer
	s.sending = !sending
	s.winner = ownershipChoose(match.cases)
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
