// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"internal/runtime/atomic"
	"unsafe"
)

const (
	// Keep a small pool across worker generations. A descriptor call
	// on main borrows the first slot until its completion is collected.
	ownershipInlineThreads = 4
	// Use the initial thread ceiling in schedinit for compute dispatch.
	// A permitted thread is created only when there is runnable work.
	ownershipComputeCeiling = 10000
	ownershipThreadFlags    = cloneFlags | _CLONE_SETTLS | _CLONE_PARENT_SETTID | _CLONE_CHILD_CLEARTID
	ownershipSystemStack    = ownershipabi.StackSize
)

// Only g0 uses the fixed system stack. The dispatched G already has
// its own guarded stack. Only buffered messages may pass directly between Ms.
// Linux clears tid and wakes its futex after the child stops executing.
type ownershipThread struct {
	_      notInHeap
	thread m
	system g
	tid    uint32
	job    uint32 // idle, worker ID or stop, plus the peer's wait bit
	stack  [ownershipSystemStack / 8]uint64
	file   guintptr // G for a descriptor job, zero for computation
	next   uint32   // previous head of the completion list
	// Only the scheduler touches the retry counters, and only
	// before a successful clone.
	backoff uint8
	skip    uint8

	// Only the scheduler touches the inventory and batch links.
	// A file helper can set finished before publishing its completion.
	// An inline M borrowed for I/O stays in the inventory. The batch
	// links compute jobs in dispatch order or reserved file helpers
	// awaiting submission. A slot belongs to at most one list.
	shared   bool  // inline slot available for either kind of work
	polls    uint8 // private to one concurrent descriptor continuation
	more     *ownershipThread
	batch    *ownershipThread
	pending  guintptr
	finished bool
}

var ownershipAux [ownershipInlineThreads]ownershipThread

// Set once on g0 before publishing any job. Threads with dynamic
// storage have the same dispatch rules as the inline helpers.
var ownershipPrimary muintptr

//go:nosplit
func ownershipOnHelper() bool {
	return getg().m != ownershipPrimary.ptr()
}

//go:noescape
func ownershipFork(t *ownershipThread) bool

//go:noescape
func ownershipJoin(t *ownershipThread)

// The scheduler owns both inventories. Reuse a mapped M across
// compute and descriptor phases before starting another one. A slot
// changes lists only after the scheduler has consumed the previous
// completion. The job word alone cannot establish this.
//
// The compute inventory starts with inline slots. Its mapped suffix
// is in submission order, with consumed slots at the front. Inspect
// just the first mapped slot so a burst of waits stays linear.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipTakeThread(file bool) *ownershipThread {
	p := &ownershipHandoff.files
	var t *ownershipThread
	if p.idle != nil {
		if p.total <= p.active {
			ownershipFatal()
		}
		t = p.idle
		p.idle = t.more
		p.total--
	} else {
		if p.total != p.active {
			ownershipFatal()
		}
		if file {
			last := &ownershipAux[len(ownershipAux)-1]
			if first := last.more; first != nil && first.pending == 0 && first.tid != 0 {
				t = first
				last.more = first.more
			}
		}
	}
	if t == nil {
		return (*ownershipThread)(ownershipMap(unsafe.Sizeof(ownershipThread{})))
	}
	if t.shared || t.pending != 0 || t.file != 0 || t.batch != nil || t.finished || t.tid == 0 {
		ownershipFatal()
	}
	t.more = nil
	return t
}

// Only a new launch or a worker parked explicitly at a loop boundary
// can run on an auxiliary M. Main cannot execute again before the join.
// If Linux cannot start a thread, the initialized G stays runnable for
// dispatch on this M. The queue order and ownership effects are unchanged.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipTryParallel(current, next *g, slots uint64, slot **ownershipThread) bool {
	if next == nil || next == &ownershipMainG {
		return false
	}
	worker := ownershipWorkerAt(next.goid - 1)
	if next == current || next.goid == 0 || next.goid > slots || next != &worker.g ||
		atomic.Load(ownershipStatus(next)) != _Grunnable {
		ownershipFatal()
	}
	own := &worker.box
	if next.stack.lo == 0 {
		if !worker.compute {
			return false
		}
		if own.state != ownershipIdle || own.payload != nil {
			ownershipFatal()
		}
		atomic.Store(ownershipStatus(next), _Gidle)
		ownershipStartWorker(next)
	} else if own.state != ownershipComputing {
		return false
	}
	// Only allocate an overflow slot for an eligible job. The scheduler
	// keeps its address stable until the kernel has cleared the join word.
	if *slot == nil {
		*slot = ownershipTakeThread(false)
	}
	t := *slot
	if !ownershipSubmit(t, uint32(next.goid), ownershipComputeJob) {
		return false
	}
	t.pending = next.guintptr()
	return true
}

// Required jobs must make progress independently of the scheduler M.
// An optional job can stay with the scheduler after a failed start.
type ownershipJob uint8

const (
	ownershipComputeJob ownershipJob = iota
	ownershipFileJob
	ownershipRequiredFileJob
)

// The scheduler owns the slot until it publishes the job. A live
// thread reads the file G only after acquiring that job. Computation
// returns the slot through the job word, I/O via the completion list.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipSubmit(t *ownershipThread, id uint32, kind ownershipJob) bool {
	file := kind != ownershipComputeJob
	if kind > ownershipRequiredFileJob || t == nil || t.pending != 0 || t.batch != nil || file && (t != &ownershipAux[ownershipFileThread] || id != 1) {
		ownershipFatal()
	}
	// Even a completed descriptor job owns this slot until the
	// scheduler has detached its completion link.
	if t.file != 0 {
		ownershipFatal()
	}
	var gp *g
	if file {
		gp = &ownershipMainG
	}
	return ownershipStartThread(t, gp, id, kind)
}

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipStartThread(t *ownershipThread, gp *g, id uint32, kind ownershipJob) bool {
	if atomic.Load(&t.job)&^ownershipWaiting != 0 || id == 0 || id >= ownershipStop || (gp == nil) != (kind == ownershipComputeJob) {
		ownershipFatal()
	}
	// A required file job cannot run on the scheduler M. Always try
	// to start it, even after recent failures to start optional jobs.
	// For optional work, retry one transient failure immediately,
	// then skip 1, 3, 7, ... opportunities, up to 255 per slot.
	if t.tid == 0 && kind != ownershipRequiredFileJob && t.skip != 0 {
		t.skip--
		return false
	}
	t.file = gp.guintptr()
	if t.tid != 0 {
		ownershipSignalThread(t, 0, id)
		return true
	}
	// No other thread can observe this slot until clone succeeds.
	atomic.Store(&t.job, id)
	if ownershipFork(t) {
		return true
	}
	atomic.Store(&t.job, 0)
	t.file = 0
	if kind == ownershipRequiredFileJob {
		ownershipFatal()
	}
	t.skip = t.backoff
	t.backoff = t.backoff<<1 | 1
	return false
}

// ownershipCompute yields at an independent computation boundary. A
// dispatch consumes the queued request before a later iteration can
// publish another. A compute helper already has its own M and keeps
// running. An I/O thread running with the idle P
// must yield in the same way as the primary M.
//
// Cancellation resumes the worker only to drop its current owners.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipCompute() bool {
	gp := getg()
	worker := ownershipWorkerAt(gp.goid - 1)
	own := &worker.box
	if gp != &worker.g || own.state != ownershipIdle || own.payload != nil {
		ownershipFatal()
	}
	if ownershipBatchActive && ownershipOnHelper() {
		return false
	}
	own.state = ownershipComputing
	ownershipPark(_Grunnable)
	if own.state == ownershipCancelled {
		return true
	}
	if own.state != ownershipComputing {
		ownershipFatal()
	}
	own.state = ownershipIdle
	return false
}

// A finite computation can outlast a timer or a descriptor wait. The
// compiler counts iterations in the current frame, so even a helper can
// park here without racing on the P's poll allowance. Preserve
// eligibility for another compute batch when the scheduler resumes us.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipQuantum() bool {
	gp := getg()
	own := &ownershipHandoff.main
	state := uint8(ownershipYielding)
	if gp != &ownershipMainG {
		w := ownershipWorkerAt(gp.goid - 1)
		if gp != &w.g {
			ownershipFatal()
		}
		own = &w.box
		state = ownershipComputing
	}
	if own.state != ownershipIdle || own.payload != nil {
		ownershipFatal()
	}
	own.state = state
	ownershipPark(_Grunnable)
	if own.state == ownershipCancelled {
		return true
	}
	if own.state != state {
		ownershipFatal()
	}
	own.state = ownershipIdle
	return false
}

// Charge every loop poll to the current dispatch, including polls
// in nested loops and callees. This bounds progress in polls, not
// wall time. A scheduler dispatch starts empty. Resuming from a
// yield or borrowing an idle processor buys one bounded interval.
const ownershipPollInterval = 64

// Only the M holding the P writes this counter. Publishing runnable
// work revokes any remaining allowance, including on a borrowed P.
var ownershipPollBudget uint8

// A loop without a finite bound must give runnable peers a turn, even
// if every channel operation succeeds immediately. First finish any
// parallel batch, as for a channel wait. Only the scheduler M publishes
// the continuation. No pointer into the suspended stack escapes.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipYield() bool {
	if ownershipBatchActive {
		// The scheduler offered idle processors after a file park.
		// Concurrent borrowers cannot share the P's counter. Each
		// charges its own M until it parks or exhausts the interval.
		// Compute jobs have no file and must still rejoin the batch.
		gp := getg()
		if gp != &ownershipMainG {
			w := ownershipWorkerAt(gp.goid - 1)
			if t := w.file; t != nil && t.polls != 0 {
				if gp != &w.g || t.file.ptr() != gp || gp.m != &t.thread {
					ownershipFatal()
				}
				t.polls--
				return false
			}
		}
		ownershipPark(_Grunnable)
		if ownershipBatchActive || ownershipOnHelper() {
			ownershipFatal()
		}
	}
	// Only the M holding the P can reach this point. A compute helper
	// first parks to rejoin the batch, even for a short computation.
	if ownershipPollBudget != 0 {
		ownershipPollBudget--
		return false
	}
	gp := getg()
	own := &ownershipHandoff.main
	if gp != &ownershipMainG {
		worker := ownershipWorkerAt(gp.goid - 1)
		if gp != &worker.g {
			ownershipFatal()
		}
		own = &worker.box
	}
	if own.state != ownershipIdle || own.payload != nil {
		ownershipFatal()
	}
	own.state = ownershipYielding
	ownershipPark(_Grunnable)
	if own.state == ownershipCancelled {
		return true
	}
	if own.state != ownershipYielding {
		ownershipFatal()
	}
	ownershipPollBudget = ownershipPollInterval - 1
	own.state = ownershipIdle
	return false
}

// The primary M is the only submitter. Each helper runs at most one
// G per assignment, then returns to its own g0 and acknowledges
// completion. Outside the P a descriptor job may run only between its
// two checked suspension points. No stack address enters a job word.
const (
	ownershipWaiting uint32 = 1 << 31
	ownershipStop           = ownershipWaiting - 1
	// The stop token and every possible worker ID must be distinct
	// even after stripping the wait bit.
	_ = uint32(ownershipStop - 1 - ownershipabi.MaxWorkerID)
)

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipServe(t *ownershipThread) {
	for {
		id := ownershipWaitThread(t, 0)
		if id == ownershipStop {
			return
		}
		gp := t.file.ptr()
		file := gp != nil
		main := gp == &ownershipMainG
		var worker *ownershipWorker
		if main {
			if id != 1 || t != &ownershipAux[ownershipFileThread] {
				ownershipFatal()
			}
		} else {
			worker = ownershipWorkerAt(uint64(id) - 1)
			if !file {
				gp = &worker.g
			}
			if gp != &worker.g || gp.goid != uint64(id) {
				ownershipFatal()
			}
		}
		// Only a compute job returns the G through the job word.
		// A descriptor job also has to publish its completion.
		for {
			ownershipDispatch(gp)
			if !file || main || !ownershipContinueFile(t, worker) {
				break
			}
		}
		// The scheduler can take the G back as soon as it observes
		// zero. Do not touch gp again until another submission.
		ownershipSignalThread(t, id, 0)
		if file {
			if main {
				id = ownershipMainFile
			}
			ownershipFinishFile(t, id)
		}
	}
}

// The atomic transition publishes the G or its completed state. Only
// the peer waiting for this transition can mark the old value. If it
// has not done so yet, its later comparison will fail and no wake is
// needed. Once marked, the kernel rechecks that exact value on entry.
//
//go:nosplit
//go:noinline
func ownershipSignalThread(t *ownershipThread, old, next uint32) {
	if atomic.Cas(&t.job, old, next) {
		return
	}
	if !atomic.Cas(&t.job, old|ownershipWaiting, next) {
		ownershipFatal()
	}
	if futex(unsafe.Pointer(&t.job), _FUTEX_WAKE_PRIVATE, 1, nil, nil, 0) < 0 {
		ownershipFatal()
	}
}

//go:nosplit
//go:noinline
func ownershipWaitThread(t *ownershipThread, old uint32) uint32 {
	waiting := old | ownershipWaiting
	for {
		job := atomic.Load(&t.job)
		if job&^ownershipWaiting != old {
			// The peer may already be waiting for our reply.
			return job &^ ownershipWaiting
		}
		if job == old && !atomic.Cas(&t.job, old, waiting) {
			continue
		}
		r := futex(unsafe.Pointer(&t.job), _FUTEX_WAIT_PRIVATE, waiting, nil, nil, 0)
		if r != 0 && r != -_EINTR && r != -_EAGAIN {
			ownershipFatal()
		}
	}
}

// End the pool only between batches. A completed job gives back the G,
// but only the kernel's clear_child_tid gives back the M and g0 stack.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipStopThreads(p *ownershipFilePool) {
	if p.staged != nil {
		ownershipFatal()
	}
	ownershipTrimThreads()
	ownershipTrimFiles(p.active)
	borrowed := p.borrowed
	for i := range ownershipAux {
		t := &ownershipAux[i]
		if t.file != 0 {
			// An outstanding descriptor call keeps its G and M alive
			// until process exit. Its kernel wait may never finish.
			if !t.shared || borrowed == 0 {
				ownershipFatal()
			}
			borrowed--
			continue
		}
		if t.tid != 0 {
			ownershipStopThread(t)
		}
	}
	if borrowed != 0 {
		ownershipFatal()
	}
}

// All compute jobs have joined. Retain only the inline helpers
// between generations. An active descriptor job on main always owns
// an inline slot and is unaffected by releasing the overflow chain.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipTrimThreads() {
	last := &ownershipAux[len(ownershipAux)-1]
	t := last.more
	last.more = nil
	for t != nil {
		next := t.more
		ownershipReleaseThread(t)
		t = next
	}
}

// A mapped thread belongs to either a compute batch or a descriptor
// job. Neither may retain the mapping when the scheduler releases it.
// A failed optional start leaves a slot with no thread to join.
//
//go:nosplit
//go:noinline
func ownershipReleaseThread(t *ownershipThread) {
	if t.shared || t.pending != 0 || t.batch != nil || t.file != 0 {
		ownershipFatal()
	}
	if t.tid != 0 {
		ownershipStopThread(t)
	}
	ownershipUnmap(uintptr(unsafe.Pointer(t)), unsafe.Sizeof(*t))
}

//go:nosplit
//go:noinline
func ownershipStopThread(t *ownershipThread) {
	ownershipSignalThread(t, 0, ownershipStop)
	ownershipJoin(t)
}
