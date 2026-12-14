// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

// OwnershipWaitFixture lives in static storage, as do the native queues it
// exercises. Zero denotes a nil link. An unknown pointer maps to -1.
type OwnershipWaitFixture struct {
	channel ownershipNativeChannel
	nodes   [4]ownershipWaitNode
}

func (f *OwnershipWaitFixture) id(s *sudog) int {
	if s == nil {
		return 0
	}
	for i := range f.nodes {
		if s == &f.nodes[i].link {
			return i + 1
		}
	}
	return -1
}

func (f *OwnershipWaitFixture) Put(send bool, id int) {
	ownershipWaitPut(&f.channel, send, &f.nodes[id-1])
}

func (f *OwnershipWaitFixture) Take(send bool) int {
	return f.id(ownershipWaitTake(&f.channel, send))
}

func (f *OwnershipWaitFixture) Remove(send bool, id int) {
	ownershipWaitRemove(&f.channel, send, &f.nodes[id-1])
}

func (f *OwnershipWaitFixture) Links(send bool) (first, last int, prev, next [4]int) {
	q := ownershipWaitQueue(&f.channel, send)
	for i := range f.nodes {
		prev[i], next[i] = f.id(f.nodes[i].link.prev), f.id(f.nodes[i].link.next)
	}
	return f.id(q.first), f.id(q.last), prev, next
}

// Seed the checked scheduler independently of the timestamp used at startup.
func OwnershipChoose(ready, seed uint64) int {
	old := ownershipHandoff.selectState
	ownershipHandoff.selectState = seed
	result := ownershipChoose(ready)
	ownershipHandoff.selectState = old
	return result
}

// The ordinary Go test runner never starts the checked scheduler. Use
// its dormant records to exercise the real park, probe and unlink logic
// without a scheduler context switch.
func ownershipTestSelector(id uint8) (*ownershipSelection, *ownershipMailbox) {
	if id == ownershipMainSelector {
		return &ownershipHandoff.mainSelect, &ownershipHandoff.main
	}
	return &ownershipHandoff.workerSelect[id-1], &ownershipHandoff.worker[id-1]
}

// Distinct payload addresses let the model check the selected case
// even with two sends from one worker on the same channel.
var ownershipTestOffers [ownershipMainSelector + 1][2]struct {
	header notInHeap
	value  uintptr
}

func OwnershipTestSelectReset() {
	h := &ownershipHandoff
	h.selectors = ownershipSelectorQueue{}
	h.selectState = 1
	for i := range h.channels {
		h.channels[i].elemBytes = 0
	}
	for id := uint8(1); id <= ownershipMainSelector; id++ {
		s, box := ownershipTestSelector(id)
		*s = ownershipSelection{}
		*box = ownershipMailbox{}
	}
}

func OwnershipTestSelectPointers() {
	for i := 1; i < len(ownershipHandoff.channels); i += 2 {
		ownershipHandoff.channels[i].elemBytes = 8
	}
}

func OwnershipTestSelectToggle(id uint8, send, recv uint16) bool {
	s, box := ownershipTestSelector(id)
	if s.queued {
		ownershipUnselect(id)
		s.queued = false
		box.state = ownershipCancelled
		s.clearOffers()
		return s.offered == 0 && s.offers[0] == nil && s.offers[63] == nil
	}
	*s = ownershipSelection{queued: true}
	s.channels[0], s.channels[63] = send, send
	s.channels[1], s.channels[62] = recv, recv
	s.send = 1 | 1<<63
	s.recv = 2 | 1<<62
	if ownershipHandoff.channels[send].elemBytes != 0 {
		s.offers[0], s.offers[63] = &ownershipTestOffers[id][0].header, &ownershipTestOffers[id][1].header
		s.offered = s.send
	} else {
		s.values[0], s.values[63] = uint64(id), uint64(id)
	}
	box.ownershipWait = ownershipWait{state: ownershipSelecting}
	ownershipSelectPut(id)
	return true
}

// 0 is no match and 255 indicates an invalid mailbox or transfer.
func OwnershipTestSelectPeer(channel uint16, sending, claim bool) uint8 {
	box, gp := ownershipSelectPeer(channel, sending, claim)
	if box == nil && gp == nil {
		return 0
	}
	for id := uint8(1); id <= ownershipMainSelector; id++ {
		s, w := ownershipTestSelector(id)
		if box != w {
			continue
		}
		expected := &ownershipMainG
		if id != ownershipMainSelector {
			expected = &ownershipWorkerG[id-1]
		}
		if gp != expected || claim == s.queued {
			return 255
		}
		if claim {
			if s.sending == sending || box.channel != channel || s.offered != 0 || s.offers[0] != nil || s.offers[63] != nil {
				return 255
			}
			if sending {
				if s.winner != 1 && s.winner != 62 || box.payload != nil {
					return 255
				}
			} else if s.winner != 0 && s.winner != 63 {
				return 255
			} else if ownershipHandoff.channels[channel].elemBytes != 0 {
				if box.payload != &ownershipTestOffers[id][s.winner/63].header {
					return 255
				}
				box.payload = nil
			} else if box.word != uint64(id) || box.payload != nil {
				return 255
			}
			box.state = ownershipMatched
		}
		return id
	}
	return 255
}

func OwnershipTestSelectOrder(order []uint8) bool {
	q := &ownershipHandoff.selectors
	var prev uint8
	for _, id := range order {
		s, _ := ownershipTestSelector(id)
		if s.channels[0]&1 != 0 && (s.offered != 1|1<<63 || s.offers[0] != &ownershipTestOffers[id][0].header || s.offers[63] != &ownershipTestOffers[id][1].header) {
			return false
		}
		if q.next[prev] != id || q.prev[id] != prev {
			return false
		}
		prev = id
	}
	return q.next[prev] == 0 && q.prev[0] == prev
}
