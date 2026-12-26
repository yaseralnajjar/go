// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// Use the dormant scheduler's static records. The test supplies the G
// explicitly at the point where a channel operation normally runs on
// the primary M. No G is actually parked or put on a run queue.
var ownershipScheduleSlot ownershipChannelSlot

// Keep the message identities distinct even when the next four
// workers reuse exactly the same slots, wait nodes and selectors.
var ownershipScheduleBase int

func OwnershipScheduleInit(capacity int, pointers bool) {
	ch := &ownershipScheduleSlot.state
	size := uintptr(0)
	if pointers {
		size = 8
	}
	ownershipChannels.base = &ownershipScheduleSlot
	ownershipChannels.count = 1
	ownershipBufferInit(ch, uintptr(capacity), size, &ownershipHandoff.inline[0])
	ownershipHandoff.selectState = 1
	ownershipScheduleBase = 0
	ownershipScheduleWorkers()
}

func ownershipScheduleWorkers() {
	for i := range 4 {
		ownershipWorkerG[i].goid = uint64(i + 1)
		ownershipWorkerG[i].selection = ownershipSelectionAt(uint64(i))
	}
}

func OwnershipScheduleReady(send bool) bool {
	return ownershipChanReady(unsafe.Pointer(&ownershipScheduleSlot.state), send)
}

// Duplicate arms use opposite ends of the mask. A claim must retire
// both offers and may transfer only the selected address.
func OwnershipSchedulePark(id int, send bool) {
	w := &ownershipWorkerG[id-1]
	s := w.selection
	*s = ownershipSelection{}
	const arms = 1<<63 | 1
	s.recv = arms
	if send {
		s.recv, s.send = 0, arms
		if ownershipScheduleSlot.state.elemBytes != 0 {
			s.offered = arms
			s.offers[0], s.offers[63] = &ownershipTestOffers[ownershipScheduleBase+id][0].header, &ownershipTestOffers[ownershipScheduleBase+id][1].header
		} else {
			s.values[0], s.values[63] = uint64(ownershipScheduleBase+id), uint64(ownershipScheduleBase+id)|1<<63
		}
	}
	w.box.state = ownershipSelecting
	ownershipSelectPut(uint32(id), s)
}

func ownershipScheduleValue(msg *ownershipMailbox) int {
	if ownershipScheduleSlot.state.elemBytes == 0 {
		return int(msg.word &^ (1 << 63))
	}
	for id := 1; id <= ownershipScheduleBase+4; id++ {
		if msg.payload == &ownershipTestOffers[id][0].header || msg.payload == &ownershipTestOffers[id][1].header {
			return id
		}
	}
	return -1
}

// A positive peer identifies a woken worker. Zero denotes a buffered
// operation, and -1 denotes a newly linked waiter. Value identifies the
// sender of the received message, even after a full buffer rotates.
func OwnershipScheduleMatch(id int, send bool) (peer, value int) {
	gp, own := &ownershipMainG, &ownershipHandoff.main
	if id != 0 {
		w := &ownershipWorkerG[id-1]
		gp, own = &w.g, &w.box
	}
	ch := &ownershipScheduleSlot.state
	head := ch.head
	msg, waiter := ownershipWaitMatch(gp, own, send)
	if msg == nil {
		own.state = ownershipReceiving
		if send {
			own.state = ownershipSending
			msg = own
		}
		peer = -1
	} else if waiter != nil {
		peer = int(waiter.goid)
		if peer < 1 || peer > 4 || msg != &ownershipWorkerG[peer-1].box {
			return -2, 0
		}
		w := &ownershipWorkerG[peer-1]
		if msg.state == ownershipSelecting {
			s := w.selection
			if s.queued || s.offered != 0 || s.offers[0] != nil || s.offers[63] != nil || s.sending == send ||
				s.winner != 0 && s.winner != 63 {
				return -2, 0
			}
			if s.sending {
				// Rotation installs the selected offer in the vacated
				// slot. A rendezvous leaves it in the sender's mailbox.
				offer := msg
				if ch.capacity != 0 {
					offer = &ch.inline.slots[head]
				}
				if ch.elemBytes != 0 {
					if offer.payload != &ownershipTestOffers[ownershipScheduleBase+peer][s.winner/63].header {
						return -2, 0
					}
				} else if offer.word != s.values[s.winner] {
					return -2, 0
				}
			}
		}
		msg.state = ownershipMatched
	}
	if send && id == 0 {
		msg.closed = true
	} else if send {
		if ownershipScheduleSlot.state.elemBytes != 0 {
			msg.payload = &ownershipTestOffers[ownershipScheduleBase+id][0].header
		} else {
			msg.word = uint64(ownershipScheduleBase + id)
		}
	} else if msg != nil {
		value = ownershipScheduleValue(msg)
		msg.payload = nil
		msg.word = 0
	}
	return
}

func OwnershipScheduleCancel(id int) bool {
	w := &ownershipWorkerG[id-1]
	ownershipWaitCancel(&w.g, w.box.state, 0)
	if w.selection.queued {
		ownershipUnselect(uint32(id), w.selection)
		w.selection.clearOffers()
	}
	if w.box.state == ownershipSending && ownershipScheduleValue(&w.box) != ownershipScheduleBase+id {
		return false
	}
	w.box.state = ownershipCancelled
	return w.selection.offered == 0 && w.selection.offers[0] == nil && w.selection.offers[63] == nil
}

func OwnershipScheduleClose() {
	ownershipScheduleSlot.state.closed = true
}

// Finish only after withdrawing the last waiter and consuming the last
// value. Leave no queue links or G pointers for the next execution.
func OwnershipScheduleFinish() bool {
	h := &ownershipScheduleSlot
	if h.state.count != 0 {
		return false
	}
	if h.state.closed {
		if h.state.elemBytes == 0 {
			if v, cancelled, ok := ownershipExchangeCore(&ownershipHandoff.main, 0, false); v != 0 || cancelled || ok {
				return false
			}
		} else if v, cancelled := ownershipExchangePointerCore(&ownershipHandoff.main, nil, false, true); v != nil || cancelled {
			return false
		}
	}
	for i := range h.state.capacity {
		if h.state.inline.slots[i].payload != nil {
			return false
		}
	}
	if !ownershipScheduleRetire() {
		return false
	}
	ownershipBufferRelease(&h.state)
	ownershipChannels.base, ownershipChannels.count = nil, 0
	ownershipHandoff.selectState = 0
	return true
}

// Only a complete join permits worker reuse. Leave the channel
// state and every queued message intact across the boundary.
func OwnershipScheduleJoin() bool {
	if ownershipScheduleBase != 0 || !ownershipScheduleRetire() {
		return false
	}
	ownershipScheduleBase = 4
	ownershipScheduleWorkers()
	return true
}

func ownershipScheduleRetire() bool {
	h := &ownershipScheduleSlot
	if h.state.selectArms != 0 || ownershipHandoff.selectors != (ownershipSelectorQueue{}) {
		return false
	}
	for _, send := range []bool{false, true} {
		if !ownershipWaitLinks(ownershipWaitQueue(&h.native, send), nil, nil) {
			return false
		}
	}
	for i := range 4 {
		w := &ownershipWorkerG[i]
		if !ownershipWaitNodeOK(&w.wait.link, nil) || w.wait.link.next != nil || w.wait.link.prev != nil ||
			w.selection.queued || w.selection.links != (ownershipSelectorQueue{}) {
			return false
		}
		w.goid = 0
		w.box = ownershipMailbox{}
		*w.selection = ownershipSelection{}
		w.selection = nil
	}
	return true
}

// Exercise the scheduler's dormant worker records. Positive steps register
// the next child, negative steps finish the named worker. Only the two
// roots can park. A wake must pass through the actual run queue.
func OwnershipTreeStep(step, next int, reverse bool) (live [2]int, wake int) {
	// Reversing the directory puts each child below its root, as
	// happens when launch order and slot order diverge after reuse.
	slot := func(id int) int {
		if reverse {
			return len(ownershipWorkerG) + 1 - id
		}
		return id
	}
	w := &ownershipWorkerG[slot(max(step, -step))-1]
	if step > 0 {
		w.goid = uint64(slot(step))
		// Distinguish a parent still registering children from a root
		// whose stack has already been released by the scheduler.
		w.atomicstatus.Store(_Grunning)
		child := &ownershipWorkerG[slot(next)-1]
		child.goid = 0
		ownershipRegisterChild(w, child)
		child.goid = uint64(slot(next))
	} else if step < -2 {
		ownershipRetireChild(w)
		w.atomicstatus.Store(_Gidle)
		w.goid = 0
	} else if w.descendants != 0 {
		w.descendants |= ownershipWaiting
		w.box.state = ownershipJoining
		w.sched.sp, w.sched.pc = 1, 1
		w.atomicstatus.Store(_Gwaiting)
	} else {
		w.atomicstatus.Store(_Gidle)
		w.goid = 0
	}
	if gp := ownershipNext(); gp != nil {
		wake = slot(int(gp.goid))
		if wake < 1 || wake > 2 || gp != &ownershipWorkerG[slot(wake)-1].g ||
			ownershipWorkerG[slot(wake)-1].box.state != ownershipMatched ||
			gp.atomicstatus.Load() != _Grunnable || ownershipNext() != nil {
			return live, -1
		}
		ownershipWorkerG[slot(wake)-1].box.state = ownershipIdle
		gp.sched.sp, gp.sched.pc, gp.goid = 0, 0, 0
		gp.atomicstatus.Store(_Gidle)
	}
	for i := range live {
		live[i] = int(ownershipWorkerG[slot(i+1)-1].descendants &^ ownershipWaiting)
	}
	return live, wake
}

// Exercise the real completion CAS and intrusive links on dormant
// helper records. Only one test owns the scheduler at a time. Within
// a trial each producer has its own record, as in the checked runtime.
const (
	OwnershipFileThreads  = ownershipInlineThreads
	OwnershipFileOffered  = ownershipFileOffered
	OwnershipFileBorrowed = ownershipFileLoan | ownershipFileOffered
	OwnershipFileRecalled = ownershipFileLoan
)

func OwnershipFileReset(state uint32) {
	ownershipFileDone.Store(uint64(state))
}

func OwnershipFileComplete(index int, holding bool) uint32 {
	t := &ownershipAux[index]
	t.finished = holding
	ownershipFinishFile(t, uint32(index+1))
	next := t.next
	t.finished = false
	t.next = 0
	return next
}

func OwnershipFileSnapshot() (state, head uint32) {
	word := ownershipFileDone.Load()
	return uint32(word), uint32(word >> 32)
}

func OwnershipFileRecall() {
	ownershipRecallFile()
}

func OwnershipFileReoffer() bool {
	return ownershipReofferFile()
}

func OwnershipFileBorrow(limit uint32) bool { return ownershipBorrowFile(limit) }

// Reserve warm descriptor slots without starting OS threads. The test
// observes the actual job words before supplying the acknowledgments.
func OwnershipFileStage(n int, turns uint32, stage bool) {
	h := &ownershipHandoff
	h.slots = uint64(n)
	for i := range n {
		t := &ownershipAux[i+1]
		t.tid, t.shared = uint32(i+1), true
		w := &ownershipWorkerG[i]
		w.goid = uint64(i + 1)
		w.atomicstatus.Store(_Grunnable)
		ownershipStartFile(w, stage, turns)
		// Later submissions must not renew the first submission's budget.
		if turns != 0 {
			turns++
		}
	}
}

func OwnershipFileSubmitted(n int) (jobs int, valid bool) {
	p := &ownershipHandoff.files
	valid = p.active == uint64(n) && p.total == p.active && p.borrowed == p.active
	for i := range n {
		w, t := &ownershipWorkerG[i], &ownershipAux[i+1]
		valid = valid && w.file == t && t.file == w.g.guintptr() && w.box.state == ownershipInFile
		if t.job != 0 {
			valid = valid && t.job == uint32(i+1) && t.batch == nil
			jobs++
		}
	}
	return
}

// An expired deadline must submit every job without sleeping. An active
// scheduler can instead encounter another descriptor continuation.
func OwnershipFileAdvance(continuation, expired bool) bool {
	if expired {
		ownershipHandoff.polls.deadline = 1
	}
	main, parks := ownershipFileReady(expired, continuation)
	ownershipHandoff.polls.deadline = 0
	return !main && parks == nil && ownershipFileDone.Load() == 0
}

func OwnershipFileDrain(n int) bool {
	for i := range n {
		t := &ownershipAux[i+1]
		ownershipSignalThread(t, uint32(i+1), 0)
		ownershipFinishFile(t, uint32(i+1))
	}
	ok := OwnershipFileAdvance(false, false)
	for i := n - 1; i >= 0; i-- {
		w, t := &ownershipWorkerG[i], &ownershipAux[i+1]
		gp := ownershipNext()
		ok = ok && gp == &w.g && w.file == nil && t.file == 0 && t.batch == nil
		w.goid, w.box.state = 0, ownershipIdle
		w.atomicstatus.Store(_Gidle)
		t.tid, t.shared, t.next = 0, false, 0
	}
	ownershipHandoff.slots = 0
	return ok && ownershipNext() == nil && ownershipHandoff.files == (ownershipFilePool{})
}

// Model a mixed completion list in publication order. Ordinary
// completions go to the run queue. Borrowers have already dispatched
// and must stay off that queue until the scheduler commits their parks.
func OwnershipFileCollect(holders int) (ready, parks []int, ok bool) {
	const n = OwnershipFileThreads
	p := &ownershipHandoff.files
	*p = ownershipFilePool{active: n, total: n, borrowed: n}
	for i := range n {
		w, t := &ownershipWorkerG[i], &ownershipAux[i]
		w.goid, w.file = uint64(i+1), t
		t.file, t.shared, t.next = w.g.guintptr(), true, uint32(i)
		w.atomicstatus.Store(_Grunnable)
		t.finished = holders&(1<<i) != 0
		if !t.finished {
			w.box.state = ownershipInFile
		} else {
			switch i % 4 {
			case 1:
				w.box.state = ownershipComputing
			case 2:
				w.atomicstatus.Store(_Gsyscall)
			case 3:
				w.atomicstatus.Store(_Gdead)
			}
		}
	}
	main, returned := ownershipCollectFiles(n)
	for returned != nil && len(parks) < n {
		parks = append(parks, int(returned.goid))
		returned, returned.schedlink = returned.schedlink.ptr(), 0
	}
	for gp := ownershipNext(); gp != nil; gp = ownershipNext() {
		ready = append(ready, int(gp.goid))
	}
	ok = !main && returned == nil && *p == (ownershipFilePool{})
	for i := range n {
		w, t := &ownershipWorkerG[i], &ownershipAux[i]
		ok = ok && w.file == nil && w.schedlink == 0 && t.file == 0 && !t.finished
		t.next, t.shared = 0, false
		w.goid, w.box.state = 0, ownershipIdle
		w.atomicstatus.Store(_Gidle)
	}
	return
}

// Static stand-ins for two mapped helpers and their successors. A
// freshly allocated slot has no thread and can be released immediately.
var ownershipTestThreads [4]ownershipThread

func OwnershipThreadChoice(file, idle, started, pending bool) (choice int, intact bool) {
	p := &ownershipHandoff.files
	last := &ownershipAux[len(ownershipAux)-1]
	a, b := &ownershipTestThreads[0], &ownershipTestThreads[1]
	c, d := &ownershipTestThreads[2], &ownershipTestThreads[3]
	// One active call has no eligible slot even if its job is done.
	*p = ownershipFilePool{active: 1, total: 1}
	if idle {
		a.tid, b.tid = 1, 2
		p.idle, a.more = a, b
		p.total += 2
	}
	last.more, c.more = c, d
	if started {
		c.tid = 3
	}
	if pending {
		c.pending = ownershipWorkerG[0].g.guintptr()
		c.finished = true
	}
	d.tid = 4
	before := c.pending
	t := ownershipTakeThread(file)
	intact = t.more == nil && p.active == 1 && c.pending == before && c.finished == pending && d.more == nil && b.more == nil
	switch t {
	case a:
		choice = 1
		intact = intact && p.total == 2 && p.idle == b && last.more == c && c.more == d
	case c:
		choice = 2
		intact = intact && p.total == 1 && p.idle == nil && last.more == d
	case b, d:
		intact = false
	default:
		intact = intact && p.total == 1 && p.idle == nil && last.more == c && c.more == d && t.tid == 0
		ownershipReleaseThread(t)
	}
	last.more = nil
	*p = ownershipFilePool{}
	a.more, c.more = nil, nil
	a.tid, b.tid, c.tid, d.tid = 0, 0, 0, 0
	c.pending, c.finished = 0, false
	return
}
