// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"unsafe"
)

// OwnershipWaitFixture exercises a native queue at a stable address. Zero denotes a nil link. An unknown pointer maps to -1.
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
// Keep a compact model with byte-sized IDs while exercising real
// selectors across block boundaries, including IDs with equal low bytes.
const ownershipTestMain = 65

// Use typed arrays so the compiler lays out and aligns the records
// independently of the scheduler's address arithmetic.
var ownershipTestBlocks struct {
	a struct {
		workers [64]ownershipWorker
		selects [64]ownershipSelection
	}
	b struct {
		workers [128]ownershipWorker
		selects [128]ownershipSelection
	}
	c struct {
		workers [256]ownershipWorker
		selects [256]ownershipSelection
	}
}

func ownershipTestID(id uint8) uint32 {
	if id == ownershipTestMain {
		return ownershipMainSelector
	}
	if id > 56 {
		return [...]uint32{63, 64, 65, 128, 129, 256, 257, 512}[id-57]
	}
	return uint32(id)
}

func ownershipTestSelector(id uint8) (*ownershipSelection, *ownershipMailbox) {
	if id == ownershipTestMain {
		return &ownershipHandoff.mainSelect, &ownershipHandoff.main
	}
	slot := uint64(ownershipTestID(id)) - 1
	worker := ownershipWorkerAt(slot)
	worker.selection = ownershipSelectionAt(slot)
	return worker.selection, &worker.box
}

// Distinct payload addresses let the model check the selected case
// even with two sends from one worker on the same channel.
var ownershipTestOffers [ownershipTestMain + 1][2]struct {
	header notInHeap
	value  uintptr
}

// Keep fuzz trials independent of the allocator.
var ownershipTestChannels [1024]ownershipChannelSlot

func OwnershipTestSelectReset() {
	h := &ownershipHandoff
	h.selectState = 1
	ownershipTestBindWorkers()
	for id := uint8(1); id <= ownershipTestMain; id++ {
		s, box := ownershipTestSelector(id)
		if s.queued {
			ownershipUnselect(ownershipTestID(id), s)
		}
		*s = ownershipSelection{}
		*box = ownershipMailbox{}
		if id != ownershipTestMain {
			ownershipWorkerAt(uint64(ownershipTestID(id)) - 1).selection = nil
		}
	}
	if h.selectors != (ownershipSelectorQueue{}) {
		ownershipFatal()
	}
	ownershipChannels.base, ownershipChannels.count = nil, 0
	ownershipWorkerBlocks = [32]*ownershipWorker{}
}

func ownershipTestBindWorkers() {
	ownershipWorkerBlocks[6] = &ownershipTestBlocks.a.workers[0]
	ownershipWorkerBlocks[7] = &ownershipTestBlocks.b.workers[0]
	ownershipWorkerBlocks[8] = &ownershipTestBlocks.c.workers[0]
}

func OwnershipTestSelectPointers() {
	ownershipTestBindWorkers()
	ownershipChannels.base = &ownershipTestChannels[0]
	ownershipChannels.count = uintptr(len(ownershipTestChannels))
	for i := 1; i < len(ownershipTestChannels); i += 2 {
		ownershipTestChannels[i].state.elemBytes = 8
	}
}

func OwnershipTestSelectToggle(id uint8, send, recv uint32) bool {
	s, box := ownershipTestSelector(id)
	if s.queued {
		ownershipUnselect(ownershipTestID(id), s)
		box.state = ownershipCancelled
		s.clearOffers()
		return s.offered == 0 && s.offers[0] == nil && s.offers[63] == nil
	}
	*s = ownershipSelection{}
	s.channels[0], s.channels[63] = send, send
	s.channels[1], s.channels[62] = recv, recv
	s.send = 1 | 1<<63
	s.recv = 2 | 1<<62
	if ownershipChannelAt(send).state.elemBytes != 0 {
		s.offers[0], s.offers[63] = &ownershipTestOffers[id][0].header, &ownershipTestOffers[id][1].header
		s.offered = s.send
	} else {
		s.values[0], s.values[63] = uint64(id), uint64(id)
	}
	box.ownershipWait = ownershipWait{state: ownershipSelecting}
	ownershipSelectPut(ownershipTestID(id), s)
	return true
}

// 0 is no match and 255 indicates an invalid mailbox or transfer.
func OwnershipTestSelectPeer(channel uint32, sending, claim bool) uint8 {
	box, gp := ownershipSelectPeer(channel, sending, claim)
	if box == nil && gp == nil {
		return 0
	}
	for id := uint8(1); id <= ownershipTestMain; id++ {
		s, w := ownershipTestSelector(id)
		if box != w {
			continue
		}
		expected := &ownershipMainG
		if id != ownershipTestMain {
			expected = &ownershipWorkerAt(uint64(ownershipTestID(id)) - 1).g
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
			} else if ownershipChannelAt(channel).state.elemBytes != 0 {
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

func OwnershipTestSelectArms(channel uint32) uint64 {
	return ownershipChannelAt(channel).state.selectArms
}

func OwnershipTestSelectOrder(order []uint8) bool {
	q := &ownershipHandoff.selectors
	var prev uint32
	for _, id := range order {
		s, _ := ownershipTestSelector(id)
		if s.channels[0]&1 != 0 && (s.offered != 1|1<<63 || s.offers[0] != &ownershipTestOffers[id][0].header || s.offers[63] != &ownershipTestOffers[id][1].header) {
			return false
		}
		if ownershipSelectorLinks(prev).next != ownershipTestID(id) || s.links.prev != prev {
			return false
		}
		prev = ownershipTestID(id)
	}
	return ownershipSelectorLinks(prev).next == 0 && q.prev == prev
}

// Exercise real table storage, including holes left by an early return.
// The caller checks that all payload, buffer and table allocations retire.
func OwnershipTestChannelTable(count uintptr) bool {
	ownershipReserveChannels(count)
	defer ownershipReleaseChannels()
	t := &ownershipChannels
	if t.count != count || (t.base == &t.inline[0]) != (count <= uintptr(len(t.inline))) {
		return false
	}
	if _, slot := ownershipFindChannel(nil); slot != nil {
		return false
	}
	for _, i := range []uint32{uint32(count - 1), 0, uint32(count / 2)} {
		ch := &ownershipChannelAt(i).state
		handle := unsafe.Pointer(ch)
		if ch.initialized {
			continue
		}
		if _, slot := ownershipFindChannel(handle); slot != nil {
			return false
		}
		ownershipBufferInit(ch, 2, 8, nil)
		if got, slot := ownershipFindChannel(handle); slot != ownershipChannelAt(i) || got != i {
			return false
		}
		if _, slot := ownershipFindChannel(unsafe.Add(handle, 1)); slot != nil {
			return false
		}
		if _, slot := ownershipFindChannel(unsafe.Pointer(&ownershipChannelAt(i).native)); slot != nil {
			return false
		}
		ownershipBufferSlot(ch, ownershipEnqueue).payload = (*notInHeap)(ownershipAlloc(8))
	}
	if count > 1<<16 {
		// Choose between two slots with identical low 16 bits.
		hi := uint32(count - 1)
		lo := hi & 0xffff
		if !OwnershipTestSelectToggle(1, hi, 0) || OwnershipTestSelectPeer(lo, false, true) != 0 ||
			OwnershipTestSelectPeer(hi, false, true) != 1 {
			return false
		}
	}
	return true
}

func OwnershipTestChannelsRetired() bool {
	return ownershipChannels.base == nil && ownershipChannels.count == 0
}

// Exercise every record, including both sides of each power of two.
// Checking against typed addresses also catches accidental padding in
// either array without reading a potentially invalid pointer.
func OwnershipTestSelectionLayout() bool {
	ownershipTestBindWorkers()
	defer func() { ownershipWorkerBlocks = [32]*ownershipWorker{} }()
	b := &ownershipTestBlocks
	for _, block := range []struct {
		start   uint64
		workers []ownershipWorker
		selects []ownershipSelection
	}{
		{0, ownershipWorkerG[:], ownershipWorkerSelections[:]},
		{64, b.a.workers[:], b.a.selects[:]},
		{128, b.b.workers[:], b.b.selects[:]},
		{256, b.c.workers[:], b.c.selects[:]},
	} {
		for i := range block.workers {
			slot := block.start + uint64(i)
			if ownershipWorkerAt(slot) != &block.workers[i] || ownershipSelectionAt(slot) != &block.selects[i] {
				return false
			}
		}
	}
	return true
}

// Check forward and reverse lookup while extending the table. Retain a
// reference to each earlier block across all subsequent allocations.
func OwnershipTestWorkerGrowth() bool {
	defer ownershipReleaseWorkers()
	for n := uint64(64); n <= 2048; n *= 2 {
		ownershipGrowWorkers(n)
		for i := n; i < n*2; i++ {
			w := ownershipWorkerAt(i)
			if w.entry != 0 || w.selection != nil {
				return false
			}
			w.entry = int(i) + 1
			s := ownershipSelectionAt(i)
			if s.channels[0] != 0 || s.values[63] != 0 {
				return false
			}
			s.channels[0] = uint32(i)
			s.values[63] = i + 1
		}
		for i := uint64(0); i < n*2; i++ {
			w := ownershipWorkerAt(i)
			if i >= 64 {
				s := ownershipSelectionAt(i)
				if w.entry != int(i)+1 || s.channels[0] != uint32(i) || s.values[63] != i+1 {
					return false
				}
			}
			if ownershipWaitOwner(&w.wait.link) != w {
				return false
			}
		}
	}
	return true
}

// Check one actual overflow mapping against the independent geometry
// of its three arrays. No other test may use the scheduler concurrently.
func OwnershipTestWorkerLayout(features uintptr, width uint64) bool {
	saved := ownershipWorkerFeatures
	ownershipWorkerFeatures = features
	defer func() { ownershipWorkerFeatures = saved }()
	ownershipGrowWorkers(width)
	defer ownershipReleaseWorkers()
	base := unsafe.Pointer(ownershipWorkerAt(width))
	offset := uintptr(width) * unsafe.Sizeof(ownershipWorker{})
	channels := features&ownershipabi.WorkerSelect != 0
	masks := features&ownershipabi.WorkerMasks != 0
	epoll := features&ownershipabi.WorkerEpoll != 0
	for i := range width {
		slot := width + i
		w := ownershipWorkerAt(slot)
		w.goid = slot + 1
		if channels {
			s := ownershipSelectionAt(slot)
			if unsafe.Pointer(s) != add(base, offset) {
				return false
			}
			if masks && &ownershipPollMasks(&w.g)[0] != &s.values[0] {
				return false
			}
			offset += unsafe.Sizeof(*s)
		} else if masks {
			m := ownershipPollMasks(&w.g)
			if unsafe.Pointer(m) != add(base, offset) {
				return false
			}
			offset += unsafe.Sizeof(*m)
		}
	}
	// The maximum vector has space for each waiter's epoll descriptor
	// plus the union of all possible mask bits.
	entries := func(waiters uintptr) uintptr {
		var n uintptr
		if epoll {
			n += waiters
		}
		if masks {
			n += 1024
		}
		if n <= uintptr(len(ownershipHandoff.polls.inline)) {
			return 0
		}
		return n
	}
	capacity := entries(2*uintptr(width) + 1)
	// Check both ends of this block's range of queue lengths.
	for _, n := range []int{int(width) + 2, 2*int(width) + 1} {
		fds, links, first := ownershipPollBuffer(n)
		if entries(uintptr(n)) == 0 {
			if first != 1 || fds != &ownershipHandoff.polls.inline[0] || links != &ownershipHandoff.polls.links[0] {
				return false
			}
			continue
		}
		if first != int(width)+2 || unsafe.Pointer(fds) != add(base, offset) || unsafe.Pointer(links) != add(base, offset+capacity*unsafe.Sizeof(*fds)) {
			return false
		}
	}
	size := offset + capacity*(unsafe.Sizeof(ownershipPollFD{})+unsafe.Sizeof(ownershipPollLinks{}))
	return size == ownershipBlockBytes(uintptr(width))
}
