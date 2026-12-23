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

// The upper word is the completion list head (worker ID, main token
// or zero). The lower word is the scheduler state and the futex word
// on little-endian Linux/amd64. Change them together: a helper may
// borrow the idle P only when no other completion is already pending.
const ownershipMainFile = ownershipStop

const (
	ownershipFileRunning  = iota // scheduler owns the P
	ownershipFileRecalled        // holder must return the P at the next park
	ownershipFileOffered         // waiting with an empty run queue
	ownershipFileBorrowed        // one helper owns the P until its next park
)

// Linux waits on the low four bytes. The aligned atomic must contain
// exactly the eight bytes of the completion word.
var ownershipFileDone atomic.Uint64

var _ [8]byte = [unsafe.Sizeof(ownershipFileDone)]byte{}

// The descriptor call has parked at ownershipEndFile. If the scheduler
// is idle we can resume that G right here. The primary M cannot run
// another G until the P returns. Other helpers can still finish their
// system calls and queue completions.
//
// A new system call may keep this M, but must first return the P.
// Reoffer only if the dispatch has created no work and the completion
// list is still empty. Otherwise the scheduler processes the park in
// exactly the same way as a dispatch on its own M.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipContinueFile(t *ownershipThread, w *ownershipWorker) bool {
	if !ownershipFileDone.CompareAndSwap(ownershipFileOffered, ownershipFileBorrowed) {
		return false
	}
	if w.file != t || t.finished || w.box.state != ownershipInFile || w.box.payload != nil || w.m != nil || atomic.Load(ownershipStatus(&w.g)) != _Grunnable {
		ownershipFatal()
	}
	h := &ownershipHandoff
	// A queued timer's deadline is immutable until it is removed.
	// Reusing the offer must preserve the scheduler's first deadline.
	launched, first := h.requested, h.timers.root
	w.box.state = ownershipIdle
	ownershipPollBudget = 0
	ownershipDispatch(&w.g)
	if w.m != nil {
		ownershipFatal()
	}
	if atomic.Load(ownershipStatus(&w.g)) == _Gsyscall && w.stack.hi-w.stack.lo <= ownershipTrimThreshold &&
		launched == h.requested && h.timers.root == first && ownershipP.runqhead == ownershipP.runqtail {
		if w.box.state != ownershipIdle || w.box.payload != nil {
			ownershipFatal()
		}
		w.box.state = ownershipInFile
		atomic.Store(ownershipStatus(&w.g), _Grunnable)
		if ownershipFileDone.CompareAndSwap(ownershipFileBorrowed, ownershipFileOffered) {
			return true
		}
		// A completion or recall raced with the return. Keep the P until the
		// scheduler can observe this dispatch's original syscall park.
		atomic.Store(ownershipStatus(&w.g), _Gsyscall)
		w.box.state = ownershipIdle
	}
	t.finished = true
	return false
}

// A helper owns its link until the successful CAS. While another
// helper holds the P, append without waking the scheduler. The holder
// must then publish its own park and wake the scheduler, since the
// list is no longer empty.
//
//go:nosplit
//go:noinline
func ownershipFinishFile(t *ownershipThread, id uint32) {
	for {
		old := ownershipFileDone.Load()
		t.next = uint32(old >> 32)
		state := uint32(old)
		next := uint64(id) << 32
		held := state == ownershipFileBorrowed || state == ownershipFileRecalled
		if t.finished && !held {
			ownershipFatal()
		}
		if held && !t.finished {
			next |= uint64(state)
		}
		if ownershipFileDone.CompareAndSwap(old, next) {
			if state != ownershipFileRunning && uint32(next) == ownershipFileRunning && futex(unsafe.Pointer(&ownershipFileDone), _FUTEX_WAKE_PRIVATE, 1, nil, nil, 0) < 0 {
				ownershipFatal()
			}
			return
		}
	}
}

// Detach the whole list in one exchange. A job acknowledgment alone
// is insufficient since the helper might still be publishing its link.
// Return a borrowed dispatch directly so its park is processed before
// any queue or timer it changed. Other workers enter the runnable FIFO.
// Main returns to the caller's scheduling decision.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipCollectFiles(id uint32) (bool, *g) {
	var returned *g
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
		if t == nil || t.file.ptr() != &w.g || w.goid != uint64(id) || p.active == 0 ||
			atomic.Load(&t.job)&^ownershipWaiting != 0 || w.m != nil {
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
		status := atomic.Load(ownershipStatus(&w.g))
		if t.finished {
			if returned != nil || w.box.state == ownershipInFile || status != _Grunnable && status != _Gsyscall && status != _Gdead {
				ownershipFatal()
			}
			returned = &w.g
			t.finished = false
		} else {
			if w.box.state != ownershipInFile || status != _Grunnable {
				ownershipFatal()
			}
			ownershipPublish(&w.g)
		}
	}
	return main, returned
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

// A timed futex wait has ended. Withdraw an unclaimed offer or stop
// its holder from offering the P again. In either case the scheduler
// must recompute the first deadline before sleeping again. A published
// completion already prevents both acquisition and reoffer, since both
// CAS operations require an empty list.
//
//go:nosplit
//go:noinline
func ownershipRecallFile() {
	for {
		old := ownershipFileDone.Load()
		var next uint64
		switch old {
		case ownershipFileOffered:
			next = ownershipFileRunning
		case ownershipFileBorrowed:
			next = ownershipFileRecalled
		default:
			return
		}
		if ownershipFileDone.CompareAndSwap(old, next) {
			return
		}
	}
}

// While a helper owns the P, only inspect the atomic word, even
// after timeout or interruption. Recall never transfers the P until
// the holder publishes its park and wakes the scheduler.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipFileReady(idle bool) (bool, *g) {
	for {
		done := ownershipFileDone.Load()
		state := uint32(done)
		var ts timespec
		var timeout *timespec
		if state == ownershipFileRunning {
			if head := uint32(done >> 32); head != 0 {
				if !ownershipFileDone.CompareAndSwap(done, 0) {
					continue
				}
				return ownershipCollectFiles(head)
			}
			if !idle {
				return false, nil
			}
			state = ownershipFileOffered
			if id := ownershipHandoff.timers.root; id != 0 {
				_, first := ownershipTimerSlot(id)
				now := ownershipNow()
				if first.word <= now {
					return false, nil
				}
				d := first.word - now
				ts.tv_sec, ts.tv_nsec = int64(d/1e9), int64(d%1e9)
				timeout = &ts
			}
			if !ownershipFileDone.CompareAndSwap(0, uint64(state)) {
				continue
			}
		} else if !idle || state != ownershipFileOffered && state != ownershipFileBorrowed && state != ownershipFileRecalled {
			ownershipFatal()
		}
		const timedOut = 110 // Linux amd64 ETIMEDOUT
		r := futex(unsafe.Pointer(&ownershipFileDone), _FUTEX_WAIT_PRIVATE, state, timeout, nil, 0)
		if r != 0 && r != -_EINTR && r != -_EAGAIN && r != -timedOut {
			ownershipFatal()
		}
		if timeout != nil {
			ownershipRecallFile()
		}
	}
}
