// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"unsafe"
)

// Each suspended scalar select owns one record, even when a channel
// occurs on both sides. No pointer into the suspended stack is retained.
// Queue membership publishes all cases at once. The primary M owns the
// records from the first readiness probe until completion or shutdown.
type ownershipSelection struct {
	send, recv [ownershipabi.MaxChannels]uint64
	values     [ownershipabi.MaxSelectCases]uint64
	winner     int
	queued     bool
	sending    bool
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
// scalar values. The compiler emits no intervening user code or park.
//
//go:nosplit
//go:noinline
func ownershipRegister(channel unsafe.Pointer, index int, sending bool, value uint64) {
	i := ownershipChannelIndex(channel) & ownershipChannelMask
	s, own := ownershipSelectionSlot()
	if own.state != ownershipIdle || s.queued || uint(index) >= ownershipabi.MaxSelectCases || ownershipHandoff.channels[i].elemBytes != 0 {
		ownershipFatal()
	}
	bit := uint64(1) << uint(index)
	if sending {
		s.values[index&ownershipCaseMask] = value
		s.send[i] |= bit
	} else {
		s.recv[i] |= bit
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
		}
		return 0, true
	}
	if own.state != ownershipMatched || s.queued {
		ownershipFatal()
	}
	// The selected arm consumes the saved exchange through the usual
	// receive/send lowering. It must not touch the queue a second time.
	own.state = ownershipSelectedRecv
	if s.sending {
		own.state = ownershipSelectedSend
	}
	for i := range s.recv {
		s.recv[i], s.send[i] = 0, 0
	}
	return s.winner, false
}

// Find the oldest parked select offering an opposite operation. A
// readiness query only observes the registration. A match first withdraws
// every losing arm by unlinking one record, then hands the mailbox to the
// normal FIFO exchange or close path. The caller publishes the wakeup.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSelectPeer(channel uint8, sending, claim bool) (*ownershipMailbox, *g) {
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
		cases := s.recv[channel&ownershipChannelMask]
		if !sending {
			cases = s.send[channel&ownershipChannelMask]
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
				peer.word = s.values[s.winner&ownershipCaseMask]
			}
		}
		return peer, waiter
	}
	return nil, nil
}
