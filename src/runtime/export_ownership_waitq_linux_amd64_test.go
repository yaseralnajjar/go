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

func OwnershipTestSelectReset() {
	h := &ownershipHandoff
	h.selectors = ownershipSelectorQueue{}
	h.selectState = 1
	for id := uint8(1); id <= ownershipMainSelector; id++ {
		s, box := ownershipTestSelector(id)
		*s = ownershipSelection{}
		box.ownershipWait = ownershipWait{}
	}
}

func OwnershipTestSelectToggle(id, send, recv uint8) {
	s, box := ownershipTestSelector(id)
	if s.queued {
		ownershipUnselect(id)
		s.queued = false
		box.state = ownershipCancelled
		return
	}
	*s = ownershipSelection{queued: true}
	s.send[send] = 1 | 1<<63
	s.recv[recv] = 2 | 1<<62
	s.values[0], s.values[63] = uint64(id), uint64(id)
	box.ownershipWait = ownershipWait{state: ownershipSelecting}
	ownershipSelectPut(id)
}

// 0 is no match and 255 indicates an invalid mailbox or transfer.
func OwnershipTestSelectPeer(channel uint8, sending, claim bool) uint8 {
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
			if s.sending == sending || box.channel != channel {
				return 255
			}
			if sending {
				if s.winner != 1 && s.winner != 62 {
					return 255
				}
			} else if (s.winner != 0 && s.winner != 63) || box.word != uint64(id) {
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
		if q.next[prev] != id || q.prev[id] != prev {
			return false
		}
		prev = id
	}
	return q.next[prev] == 0 && q.prev[0] == prev
}
