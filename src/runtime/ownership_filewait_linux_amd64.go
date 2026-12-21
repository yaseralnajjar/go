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
// that has yet to run. Only the scheduler touches idle. Cache up to the
// compute helper count across bursts, without limiting concurrent calls.
type ownershipFilePool struct {
	active uint64
	idle   [ownershipHelpers]*ownershipThread
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipStartFile(w *ownershipWorker) {
	p := &ownershipHandoff.files
	if w.file != nil || w.goid == 0 || w.goid > ownershipHandoff.requested || w.box.state != ownershipIdle || w.box.payload != nil {
		ownershipFatal()
	}
	var t *ownershipThread
	for i := range p.idle {
		if p.idle[i] != nil {
			t, p.idle[i] = p.idle[i], nil
			break
		}
	}
	if t == nil {
		t = (*ownershipThread)(ownershipMap(unsafe.Sizeof(*t)))
	}
	w.file = t
	w.box.state = ownershipInFile
	p.active++
	if !ownershipStartThread(t, &w.g, uint32(w.goid), ownershipRequiredFileJob) {
		ownershipFatal()
	}
}

//go:nosplit
//go:noinline
func ownershipReleaseFile(t *ownershipThread) {
	ownershipStopThread(t)
	ownershipUnmap(uintptr(unsafe.Pointer(t)), unsafe.Sizeof(*t))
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
		for i := range p.idle {
			if p.idle[i] == nil {
				p.idle[i], t = t, nil
				break
			}
		}
		if t != nil {
			ownershipReleaseFile(t)
		}
		ownershipPublish(&w.g)
	}
	return main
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
