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
	limit    uint32 // processor limit, immutable after startup
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipStartFile(w *ownershipWorker) {
	p := &ownershipHandoff.files
	if w.file != nil || w.goid == 0 || w.goid > ownershipHandoff.slots || w.box.state != ownershipIdle || w.box.payload != nil {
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
	if t == nil {
		t = ownershipTakeThread(true)
	} else {
		if !t.shared || t.batch != nil {
			ownershipFatal()
		}
		p.borrowed++
	}
	p.total++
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

// The low bit opens the offer. Each borrower adds one unit above
// that bit. The scheduler can detach the list only when the entire
// low word is zero. The processor ceiling fits in 31 bits.
const (
	ownershipFileRunning        = 0
	ownershipFileOffered        = 1
	ownershipFileLoan           = 2
	_                    uint32 = ownershipComputeCeiling*ownershipFileLoan + ownershipFileOffered
)

// Linux waits on the low four bytes. The aligned atomic must contain
// exactly the eight bytes of the completion word.
var ownershipFileDone atomic.Uint64

var _ [8]byte = [unsafe.Sizeof(ownershipFileDone)]byte{}

// An open offer and an empty completion list are both necessary.
// A pending completion closes admission even before the final borrower
// has released its processor. The limit includes the primary M, which
// cannot run a G while the offer is outstanding.
//
//go:nosplit
//go:noinline
func ownershipBorrowFile(limit uint32) bool {
	// A full offer can lose a borrower as soon as the next G enters
	// a syscall. Use the runtime's short spin allowance before forcing
	// the entire group to return. Never wait on a closed offer.
	spins := mutexActiveSpinCount
	for {
		old := ownershipFileDone.Load()
		if old>>32 != 0 || old&ownershipFileOffered == 0 {
			return false
		}
		if uint32(old)/ownershipFileLoan >= limit {
			if spins == 0 {
				return false
			}
			spins--
			procyieldAsm(mutexActiveSpinSize)
			continue
		}
		if ownershipFileDone.CompareAndSwap(old, old+ownershipFileLoan) {
			return true
		}
	}
}

// Return one processor before reentering the kernel. Losing a race
// to another borrower only changes the count. A recall or published
// completion requires the caller to publish its own park instead.
//
//go:nosplit
//go:noinline
func ownershipReofferFile() bool {
	for {
		old := ownershipFileDone.Load()
		if old>>32 != 0 || old&ownershipFileOffered == 0 {
			return false
		}
		if old < ownershipFileLoan {
			ownershipFatal()
		}
		if ownershipFileDone.CompareAndSwap(old, old-ownershipFileLoan) {
			return true
		}
	}
}

// The worker parked at ownershipEndFile. Its M can resume it directly
// while the scheduler waits. A single borrower can use the P. When the
// scheduler permits concurrent borrowers, each runs under the same
// restrictions as a compute batch and parks before touching the queues.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipContinueFile(t *ownershipThread, w *ownershipWorker) bool {
	h := &ownershipHandoff
	for ownershipBorrowFile(h.files.limit) {
		if w.file != t || t.finished || w.box.state != ownershipInFile || w.box.payload != nil || w.m != nil || atomic.Load(ownershipStatus(&w.g)) != _Grunnable {
			ownershipFatal()
		}
		// A queued timer's deadline is immutable until it is removed.
		// Reusing the offer must preserve the scheduler's first deadline.
		launched, first := h.requested, h.timers.root
		w.box.state = ownershipIdle
		// Acquiring a processor is itself a scheduling point. A
		// borrower must return within one polling interval or at
		// the next park. Reentry after a syscall requires a fresh
		// loan, so neither a completion nor a recall can be bypassed.
		if ownershipBatchActive {
			t.polls = ownershipPollInterval - 1
		} else {
			ownershipPollBudget = ownershipPollInterval - 1
		}
		ownershipDispatch(&w.g)
		t.polls = 0
		if w.m != nil {
			ownershipFatal()
		}
		if w.interest.fd != 0 || atomic.Load(ownershipStatus(&w.g)) != _Gsyscall || w.stack.hi-w.stack.lo > ownershipTrimThreshold ||
			launched != h.requested || h.timers.root != first || ownershipP.runqhead != ownershipP.runqtail {
			t.finished = true
			break
		}
		if w.box.state != ownershipIdle || w.box.payload != nil {
			ownershipFatal()
		}
		w.box.state = ownershipInFile
		atomic.Store(ownershipStatus(&w.g), _Grunnable)
		if !ownershipReofferFile() {
			// Keep the loan until publication and give the scheduler
			// the original park, including any completed probe.
			atomic.Store(ownershipStatus(&w.g), _Gsyscall)
			w.box.state = ownershipIdle
			t.finished = true
			break
		}
		if w.waitreason == waitReasonZero {
			return true // enter the pending syscall without a P
		}
		// The probe has already run. The helper still owns the G,
		// but must acquire a fresh P before returning to the caller.
		// A recall or a competing completion closes admission.
		if w.waitreason != waitReasonIOWait {
			ownershipFatal()
		}
		w.waitreason = waitReasonZero
	}
	return false
}

// A helper owns its link until publication. A borrower returns its
// processor in that same exchange. The last borrower wakes the
// scheduler, or the first completion if no processor was borrowed.
//
//go:nosplit
//go:noinline
func ownershipFinishFile(t *ownershipThread, id uint32) {
	for {
		old := ownershipFileDone.Load()
		t.next = uint32(old >> 32)
		state := uint32(old)
		next := uint64(id) << 32
		if t.finished {
			if state < ownershipFileLoan {
				ownershipFatal()
			}
			state -= ownershipFileLoan
		}
		if state >= ownershipFileLoan {
			next |= uint64(state)
		}
		if ownershipFileDone.CompareAndSwap(old, next) {
			if uint32(old) != ownershipFileRunning && uint32(next) == ownershipFileRunning && futex(unsafe.Pointer(&ownershipFileDone), _FUTEX_WAKE_PRIVATE, 1, nil, nil, 0) < 0 {
				ownershipFatal()
			}
			return
		}
	}
}

// Detach the whole list in one exchange. A job acknowledgment alone
// is insufficient since the helper might still be publishing its link.
// Borrowers have already run. Link their detached Gs in publication
// order for the scheduler to commit each park before dispatching new
// work. Ordinary completions enter the runnable FIFO as before.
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
			if w.schedlink != 0 || w.box.state == ownershipInFile || status != _Grunnable && status != _Gsyscall && status != _Gdead {
				ownershipFatal()
			}
			w.schedlink = returned.guintptr()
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

// A timed wait ended. Close admission without taking a processor
// away from a running worker. A nonempty list already prevents both
// borrowing and reoffering until the scheduler collects it.
//
//go:nosplit
//go:noinline
func ownershipRecallFile() {
	for {
		old := ownershipFileDone.Load()
		if old>>32 != 0 || old&ownershipFileOffered == 0 || ownershipFileDone.CompareAndSwap(old, old&^ownershipFileOffered) {
			return
		}
	}
}

// While the offer is outstanding only inspect the atomic word, even
// after timeout or interruption. A recall preserves every running
// borrower until it publishes its park.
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
		op := int32(_FUTEX_WAIT_PRIVATE)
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
			if deadline := ownershipWaitDeadline(); deadline != 0 {
				if deadline <= ownershipNow() {
					return false, nil
				}
				// A relative timeout would restart the elapsed part of
				// the wait if this M were descheduled before futex.
				// WAIT_BITSET uses an absolute CLOCK_MONOTONIC time.
				const waitBitset = 9
				op = waitBitset | _FUTEX_PRIVATE_FLAG
				ts.tv_sec, ts.tv_nsec = int64(deadline/1e9), int64(deadline%1e9)
				timeout = &ts
			}
			if !ownershipFileDone.CompareAndSwap(0, uint64(state)) {
				continue
			}
		} else if !idle || state/ownershipFileLoan > ownershipHandoff.files.limit {
			ownershipFatal()
		}
		const timedOut = 110 // Linux amd64 ETIMEDOUT
		r := futex(unsafe.Pointer(&ownershipFileDone), op, state, timeout, nil, ^uint32(0))
		if r != 0 && r != -_EINTR && r != -_EAGAIN && r != -timedOut {
			ownershipFatal()
		}
		if timeout != nil {
			ownershipRecallFile()
		}
	}
}
