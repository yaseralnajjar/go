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
type ownershipSelection struct {
	// Store channel identities per arm. The size and reset cost of a
	// selection are independent of the number of program channels.
	channels   [ownershipabi.MaxSelectCases]uint16
	send, recv uint64
	values     [ownershipabi.MaxSelectCases]uint64
	// Offers borrow from suspended frames. Exactly one can move,
	// and only after the scheduler removes the entire selection.
	offers  [ownershipabi.MaxSelectCases]*notInHeap
	offered uint64
	winner  int
	queued  bool
	sending bool
}

// An intrusive FIFO contains only parked selectors. ID zero is the
// sentinel, workers use their launch IDs, and main uses the final ID.
// Mask every access so even unoptimized code needs no bounds panic.
const (
	ownershipMainSelector = ownershipabi.MaxWorkers + 1
	ownershipSelectorMask = 2*ownershipabi.MaxWorkers - 1
	ownershipCaseMask     = ownershipabi.MaxSelectCases - 1
)

type ownershipSelectorQueue struct {
	next, prev [ownershipSelectorMask + 1]uint8
}

//go:nosplit
//go:noinline
func ownershipSelectPut(id uint8) {
	q := &ownershipHandoff.selectors
	i := id & ownershipSelectorMask
	tail := q.prev[0] & ownershipSelectorMask
	if id == 0 || id > ownershipMainSelector || tail == i || q.next[tail] != 0 || q.prev[i] != 0 || q.next[i] != 0 {
		ownershipFatal()
	}
	q.prev[i] = tail
	q.next[tail], q.prev[0] = id, id
}

//go:nosplit
//go:noinline
func ownershipUnselect(id uint8) {
	q := &ownershipHandoff.selectors
	i := id & ownershipSelectorMask
	left, right := q.prev[i]&ownershipSelectorMask, q.next[i]&ownershipSelectorMask
	if id == 0 || id > ownershipMainSelector || q.next[left] != id || q.prev[right] != id {
		ownershipFatal()
	}
	q.next[left], q.prev[right] = right, left
	q.prev[i], q.next[i] = 0, 0
}

//go:nosplit
//go:noinline
func ownershipSelectionSlot() (*ownershipSelection, *ownershipMailbox) {
	h := &ownershipHandoff
	gp := getg()
	if gp == &ownershipMainG {
		return &h.mainSelect, &h.main
	}
	i := (gp.goid - 1) & ownershipWorkerMask
	if gp.goid == 0 || gp.goid > ownershipabi.MaxWorkers || gp != &ownershipWorkerG[i] {
		ownershipFatal()
	}
	return &h.workerSelect[i], &h.worker[i]
}

// Register is called only after all probes failed. Arguments are saved
// scalars or stable owner slots. The compiler emits no intervening user code or park.
//
//go:nosplit
//go:noinline
func ownershipRegister(channel unsafe.Pointer, index int, sending bool, value uint64, payload *notInHeap) {
	i := ownershipChannelIndex(channel) & ownershipChannelMask
	s, own := ownershipSelectionSlot()
	if own.state != ownershipIdle || s.queued || uint(index) >= ownershipabi.MaxSelectCases ||
		(sending && ownershipHandoff.channels[i].elemBytes != 0) != (payload != nil) {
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
			s.offered |= bit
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
	id := uint8(getg().goid)
	if own == &h.main {
		id = ownershipMainSelector
	}
	if own.state != ownershipIdle || s.queued {
		ownershipFatal()
	}
	ownershipSelectPut(id)
	s.queued = true
	own.state = ownershipSelecting
	ownershipPark(_Grunnable)
	if own.state == ownershipCancelled {
		if s.queued {
			ownershipUnselect(id)
			s.queued = false
			s.clearOffers()
			return 0, true
		}
		if h.channels[own.channel&ownershipChannelMask].elemBytes == 0 {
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
func ownershipSelectPeer(channel uint16, sending, claim bool) (*ownershipMailbox, *g) {
	h := &ownershipHandoff
	q := &h.selectors
	for id := q.next[0]; id != 0; id = q.next[id&ownershipSelectorMask] {
		s, peer, waiter := &h.mainSelect, &h.main, &ownershipMainG
		if id != ownershipMainSelector {
			i := (id - 1) & ownershipWorkerMask
			s, peer, waiter = &h.workerSelect[i], &h.worker[i], &ownershipWorkerG[i]
		}
		if id > ownershipMainSelector || !s.queued || peer.state != ownershipSelecting || waiter == getg() {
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
			ownershipUnselect(id)
			s.queued = false
			s.sending = !sending
			s.winner = ownershipChoose(cases)
			peer.channel = channel
			if !sending {
				winner := s.winner & ownershipCaseMask
				if h.channels[channel&ownershipChannelMask].elemBytes != 0 {
					peer.payload = s.offers[winner]
					if peer.payload == nil {
						ownershipFatal()
					}
				} else {
					peer.word = s.values[winner]
				}
			}
			s.clearOffers()
		}
		return peer, waiter
	}
	return nil, nil
}
