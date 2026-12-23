// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// A blocking descriptor must never occupy the last M that can run
// another goroutine. Main can borrow a compute slot. Worker calls use
// independent Ms since any number of them may be waiting for a writer
// that has yet to run. Only the scheduler touches the pool and the
// inventory. A borrowed inline M counts toward both active and total
// only while on loan. Only mapped Ms may appear on the idle list.
type ownershipFilePool struct {
	active   uint64 // includes completions not yet collected
	total    uint64 // active plus idle
	borrowed uint64 // active inline slots
	idle     *ownershipThread
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipStartFile(w *ownershipWorker) {
	p := &ownershipHandoff.files
	if w.file != nil || w.goid == 0 || w.goid > ownershipHandoff.requested || w.box.state != ownershipIdle || w.box.payload != nil {
		ownershipFatal()
	}
	// Main can need its own slot to unblock a worker. Skip it even
	// when idle. A joined compute job still owns its slot until the
	// scheduler has consumed the pending G in queue order.
	var t *ownershipThread
	for i := ownershipFileThread + 1; i < len(ownershipAux); i++ {
		slot := &ownershipAux[i]
		if slot.file == 0 && slot.pending == 0 {
			if slot.tid != 0 {
				t = slot
				break
			}
			if t == nil && p.idle == nil {
				t = slot
			}
		}
	}
	switch {
	case t != nil:
		if !t.shared || t.batch != nil {
			ownershipFatal()
		}
		p.borrowed++
		p.total++
	case p.idle != nil:
		t = p.idle
		if p.active >= p.total || t.shared || t.file != 0 || t.pending != 0 {
			ownershipFatal()
		}
		p.idle, t.more = t.more, nil
	default:
		if p.total != p.active {
			ownershipFatal()
		}
		t = (*ownershipThread)(ownershipMap(unsafe.Sizeof(*t)))
		p.total++
	}
	w.file = t
	w.box.state = ownershipInFile
	p.active++
	if !ownershipStartThread(t, &w.g, uint32(w.goid), ownershipRequiredFileJob) {
		ownershipFatal()
	}
}

// The completion head is either a worker ID, the reserved main token,
// zero or an empty list with a sleeping consumer. A helper owns its
// link until the successful CAS. Only the scheduler detaches lists and
// it may recycle the M immediately after consuming its link.
const ownershipMainFile = ownershipStop

var ownershipFileDone uint32

//go:nosplit
//go:noinline
func ownershipFinishFile(t *ownershipThread, id uint32) {
	for {
		head := atomic.Load(&ownershipFileDone)
		t.next = head &^ ownershipWaiting
		if atomic.Cas(&ownershipFileDone, head, id) {
			if head == ownershipWaiting && futex(unsafe.Pointer(&ownershipFileDone), _FUTEX_WAKE_PRIVATE, 1, nil, nil, 0) < 0 {
				ownershipFatal()
			}
			return
		}
	}
}

// Detach the whole list in one exchange. A job acknowledgment alone
// is insufficient since the helper might still be publishing its link.
// Main returns to the caller's scheduling decision. Other completions
// enter the same FIFO as channel and timer wakeups.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipCollectFiles(id uint32) bool {
	p := &ownershipHandoff.files
	main := false
	for id != 0 {
		if id == ownershipMainFile {
			t := &ownershipAux[ownershipFileThread]
			if main || ownershipFileState != ownershipFileActive || t.file.ptr() != &ownershipMainG || atomic.Load(&t.job)&^ownershipWaiting != 0 {
				ownershipFatal()
			}
			main = true
			id = t.next
			t.file = 0
			continue
		}
		w := ownershipWorkerAt(uint64(id) - 1)
		t := w.file
		if t == nil || t.file.ptr() != &w.g || w.goid != uint64(id) || w.box.state != ownershipInFile || p.active == 0 ||
			atomic.Load(&t.job)&^ownershipWaiting != 0 || w.m != nil || atomic.Load(ownershipStatus(&w.g)) != _Grunnable {
			ownershipFatal()
		}
		id = t.next
		w.file, t.file = nil, 0
		p.active--
		if t.shared {
			if p.borrowed == 0 || p.total == 0 {
				ownershipFatal()
			}
			p.borrowed--
			p.total--
		} else {
			if t.more != nil {
				ownershipFatal()
			}
			t.more, p.idle = p.idle, t
		}
		ownershipPublish(&w.g)
	}
	return main
}

// A completion still on ownershipFileDone counts as active. It cannot
// be reused or joined until ownershipCollectFiles takes back its link.
// The helper may read its job word until ownershipReleaseThread joins it.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipTrimFiles(keep uint64) {
	p := &ownershipHandoff.files
	if keep < p.active || p.total < p.active || p.borrowed > p.active {
		ownershipFatal()
	}
	for p.total > keep {
		t := p.idle
		if t == nil {
			ownershipFatal()
		}
		p.idle, t.more = t.more, nil
		p.total--
		ownershipReleaseThread(t)
	}
	if (p.idle == nil) != (p.active == p.total) {
		ownershipFatal()
	}
}

// An idle scheduler waits on the same word that publishes a completed
// call. The CAS covers completion before arming and the kernel rechecks
// the marker on entry. Recompute the next deadline after interruptions.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipFileReady(idle bool) bool {
	if !idle && atomic.Load(&ownershipFileDone) == 0 {
		return false
	}
	for {
		if head := atomic.Xchg(&ownershipFileDone, 0) &^ ownershipWaiting; head != 0 {
			return ownershipCollectFiles(head)
		}
		if !idle {
			return false
		}
		var ts timespec
		var timeout *timespec
		if id := ownershipHandoff.timers.root; id != 0 {
			_, first := ownershipTimerSlot(id)
			now := ownershipNow()
			if first.word <= now {
				return false
			}
			d := first.word - now
			ts.tv_sec, ts.tv_nsec = int64(d/1e9), int64(d%1e9)
			timeout = &ts
		}
		if !atomic.Cas(&ownershipFileDone, 0, ownershipWaiting) {
			continue
		}
		const timedOut = 110 // Linux amd64 ETIMEDOUT
		r := futex(unsafe.Pointer(&ownershipFileDone), _FUTEX_WAIT_PRIVATE, ownershipWaiting, timeout, nil, 0)
		if r != 0 && r != -_EINTR && r != -_EAGAIN && r != -timedOut {
			ownershipFatal()
		}
	}
}
