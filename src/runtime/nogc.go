// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc

// A runtime without a garbage collector.
//
// nogc is a constant, so the compiler drops the code that it excludes. The
// functions through which the rest of the runtime enters the collector return
// at once if nogc is set. They are then inlined, and the linker finds no
// reference to the collector. TestNoGCSymbols checks that.
//
// This runtime does not free the memory that a program allocates with new,
// make and so on. That memory comes from mallocgc and stays allocated until
// the program exits. Finalizers and cleanups never run, and weak pointers
// never become nil. Only memory from ownalloc can be freed. With the build tag
// goownership.heap too, mallocgc uses ownalloc. See ownheap.go.
//
// # Records of the runtime
//
// An ordinary runtime leaves many of its own records to the collector, too.
// Here, a record is freed only if it is known when it is last accessed. These
// come from ownalloc:
//
//   - sudogs and defer records, which are freed by a trim,
//   - the state that recovery saves for open-coded defers.
//
// If other threads may still look at a record when its owner is done with it,
// it is kept for the next owner instead, as is the g of a dead goroutine in any
// runtime. There are then never more of them than were in use at one time:
//
//   - the timer that a goroutine uses to sleep, which stays with its g,
//   - on Linux, the m of a thread that has exited, its g0 and its gsignal, and
//     all that belongs to the m (see recyclem). Other systems keep more state
//     in an m, so there, each thread that exits leaves about 5 KiB behind.
//
// These records are never freed, so a program that keeps making them grows:
//
//   - What the program can hold a reference to, such as channels, timers, maps,
//     strings, runtime errors, pinners and the results of profiles. Only the
//     compiler can find out when the program is done with them. This includes
//     the coroutine behind iter.Pull, and the list of the defers in the body of
//     a range-over-func loop. An iterator may keep the functions that use
//     them, and calling those late must still panic.
//   - What AddCleanup allocates to call the cleanup: a closure, and a copy of
//     the argument. Stop does not free them.
//   - The records of the finalizers, cleanups and weak pointers of an object,
//     until the object itself is freed.
//   - The buffers of each CPU profile and of each execution trace. A trace also
//     adds tables of stacks and lists of goroutines for as long as it runs. This
//     includes a flight recorder, which usually runs all the time.
//   - The bubble of each call of synctest.Run.
//   - The records of GODEBUG=tracebackancestors, and the chunks of user arenas
//     (GOEXPERIMENT=arenas), which are reused only after a GC cycle.
//
// # Trimming
//
// Without a collector, something else has to give back the memory that the
// runtime itself keeps for reuse. A trim, which takes the place of the
// periodic GC, does that for
//
//   - the stacks of dead goroutines,
//   - half of each stack of which less than a quarter is in use,
//   - the sudogs and defer records in the central lists,
//   - the channels and timers that wait in ownWaiting (see ownheap.go),
//   - the objects cached by ownalloc,
//   - free pages, which the scavenger returns to the operating system.
//
// All of these are known to be free from the lists they are on, or from the
// stack pointer of a stopped goroutine. A trim never looks for pointers to
// find out whether memory is in use. (Moving a stack adjusts the pointers in
// it, using the same stack maps as when it grows.)
//
// A trim does not empty sync.Pools. Nothing could free the objects, so a
// program that uses a pool again after a pause would allocate them once more
// and grow without limit. Keeping them bounds a pool by its peak use.

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// nogc reports whether the runtime is built without a garbage collector.
const nogc = true

// trimPeriod is the minimum time between two periodic trims in nanoseconds.
const trimPeriod = 5e9

// trimmer is the state that determines when to trim. It is written by trim
// while holding gcsema, and read by sysmon.
var trimmer struct {
	last  atomic.Int64  // when the last trim ended
	ticks atomic.Uint32 // schedticks at that time
	again atomic.Bool   // whether the last trim may have left something to do

	// What the last trim told the scavenger to work on.
	free, mapped uint64
	limit        int64
}

// trimDue reports whether it is time for a trim.
func trimDue(now int64) bool {
	return now >= trimNext() && trimNeeded() && panicking.Load() == 0
}

// trimWait returns how long sysmon may sleep before the next trim if the
// program remains idle.
func trimWait(now int64) int64 {
	if !trimNeeded() {
		return maxWhen
	}
	return max(trimNext()-now, 0)
}

// trimNext returns the earliest time for the next periodic trim.
func trimNext() int64 {
	return max(trimmer.last.Load(), runtimeInitTime) + trimPeriod
}

// trimNeeded reports whether there may be something to trim. After a trim
// that found nothing, that takes a goroutine that has run since. An idle
// program is therefore trimmed a few times and then left alone.
func trimNeeded() bool {
	return trimmer.again.Load() || trimmer.ticks.Load() != schedticks()
}

// schedticks returns a number that changes whenever a P runs a goroutine.
func schedticks() uint32 {
	var ticks uint32
	lock(&allpLock)
	for _, pp := range allp {
		if pp != nil {
			ticks += pp.schedtick + pp.syscalltick
		}
	}
	unlock(&allpLock)
	return ticks
}

// trim gives back memory that the runtime keeps for reuse. It does not stop
// the world.
//
// It must be called on a user stack without holding any locks, and may block.
func trim() {
	// As during a GC cycle, there is no other trim, and the number of Ps
	// does not change.
	semacquire(&gcsema)

	if ownheap {
		owntrimtimers()
	}
	found := trimStacks()
	if trimRecords() {
		found = true
	}
	if ownheap {
		if ownreclaimall() {
			found = true
		}
	}
	ownflush()
	if trimPages() {
		found = true
	}

	// If another P is running, its goroutine may free something without
	// being scheduled again.
	trimmer.again.Store(found || sched.npidle.Load() != gomaxprocs-1)
	trimmer.ticks.Store(schedticks())
	trimmer.last.Store(nanotime())
	semrelease(&gcsema)
}

// trimStacks frees the stacks of dead goroutines and shrinks those of other
// goroutines. It reports whether there were any.
func trimStacks() (found bool) {
	found = !sched.gFree.stack.empty()
	systemstack(markrootFreeGStacks)

	me := getg()
	forEachGRace(func(gp *g) {
		// Don't stop goroutines for nothing. If the stack is changing,
		// this may see a wrong size, but the next trim will not.
		if gp.stack.hi-gp.stack.lo <= fixedStack {
			return
		}
		if gp == me {
			gp.preemptShrink = true
			return
		}
		systemstack(func() {
			// As in markroot, two goroutines that suspend each other
			// must not deadlock.
			casGToWaitingForSuspendG(me, _Grunning, waitReasonGarbageCollectionScan)
			if stopped := suspendG(gp); !stopped.dead {
				if isShrinkStackSafe(gp) {
					size := gp.stack.hi - gp.stack.lo
					shrinkstack(gp)
					if gp.stack.hi-gp.stack.lo != size {
						found = true
					}
				} else {
					// Shrink the stack at the next safe point.
					gp.preemptShrink = true
				}
				resumeG(stopped)
			}
			casgstatus(me, _Gwaiting, _Grunning)
		})
	})
	return found
}

// trimRecords frees the sudogs and defer records in the central lists, and
// empties the stack cache of each P. It reports whether there were any records.
func trimRecords() (found bool) {
	lock(&sched.sudoglock)
	sg := sched.sudogcache
	sched.sudogcache = nil
	unlock(&sched.sudoglock)

	lock(&sched.deferlock)
	d := sched.deferpool
	sched.deferpool = nil
	unlock(&sched.deferlock)

	// A goroutine that has readied another one may still read the sudog
	// that the other one has released since (see semrelease1). It cannot
	// be preempted in between, so it is done when its P has been at a safe
	// point.
	semacquire(&worldsema)
	forEachP(waitReasonFlushProcCaches, func(pp *p) {
		stackcache_clear(pp.mcache)
		if ownheap {
			ownretirewait(pp.id)
		}
	})
	semrelease(&worldsema)

	found = sg != nil || d != nil
	for sg != nil {
		next := sg.next
		freerecord(unsafe.Pointer(sg), unsafe.Sizeof(*sg))
		sg = next
	}
	for d != nil {
		next := d.link
		freerecord(unsafe.Pointer(d), unsafe.Sizeof(*d))
		d = next
	}
	return found
}

// trimPages makes the scavenger return free pages to the operating system.
// It reports whether there may be more to do when the scavenger is done.
func trimPages() (more bool) {
	free, mapped := gcController.heapFree.load(), gcController.mappedReady.Load()
	limit := gcController.memoryLimit.Load()
	if free == trimmer.free && mapped == trimmer.mapped && limit == trimmer.limit {
		// The scavenger has already seen these pages.
		return false
	}
	trimmer.free, trimmer.mapped, trimmer.limit = free, mapped, limit

	// Like gcPaceScavenger, retain some free pages for new allocations. The
	// heap is a small part of the memory in use, since stacks and objects
	// from ownalloc don't count toward it, so consider all of it.
	goal := gcController.heapInUse.load() + (mapped-free)*retainExtraPercent/100
	systemstack(func() {
		lock(&mheap_.lock)
		// As after a GC cycle, let the scavenger look at all pages again.
		mheap_.pages.scav.index.nextGen()
		// This sets the goal for the memory limit. Without heap goals, it
		// leaves the other one to us.
		gcPaceScavenger(gcController.memoryLimit.Load(), 0, 0)
		more = scavenge.memoryLimitGoal.Load() != ^uint64(0)
		if heapRetained() > goal {
			scavenge.gcPercentGoal.Store(goal)
			more = true
		}
		unlock(&mheap_.lock)
	})
	if more {
		scavenger.wake()
	}
	return more
}

// newrecord returns zeroed memory for a record of the runtime, to be released
// by freerecord. It may be called where ownalloc may be.
func newrecord(size uintptr) unsafe.Pointer {
	// For readownstats, don't stop between the two steps.
	mp := acquirem()
	p := ownalloc(size)
	ownRecordBytes.Add(int64(roundupsize(size, true)))
	if ownheap {
		owncountrecord(1)
	}
	if ownclaims {
		s := spanOfUnchecked(uintptr(p))
		atomic.Storeuintptr(ownword(s, s.objIndex(uintptr(p))), ownPermanent)
	}
	releasem(mp)
	return p
}

// freerecord releases memory returned by newrecord for the same size.
func freerecord(p unsafe.Pointer, size uintptr) {
	mp := acquirem()
	ownfree(p, size)
	ownRecordBytes.Add(-int64(roundupsize(size, true)))
	if ownheap {
		owncountrecord(-1)
	}
	releasem(mp)
}

// takeRecords moves the sudogs and defer records that pp caches to the central
// lists. The world must be stopped.
func takeRecords(pp *p) {
	// Neither list is in use, because the goroutines that use them are not
	// preemptible. Don't lock them, since the caller holds sched.lock, and
	// there is no order between that and their locks.
	assertWorldStopped()
	for _, sg := range pp.sudogcache {
		sg.next = sched.sudogcache
		sched.sudogcache = sg
	}
	for _, d := range pp.deferpool {
		d.link = sched.deferpool
		sched.deferpool = d
	}
}

// exited holds the records of threads that have exited, for new threads.
var exited struct {
	lock mutex // a leaf lock
	m    *m    // linked through freelink
	g    gList
}

// newmrecord returns an m for a new thread. If it is that of a thread that has
// exited, it is as recyclem left it.
func newmrecord() *m {
	lock(&exited.lock)
	mp := exited.m
	if mp != nil {
		exited.m = mp.freelink
		mp.freelink = nil
	}
	unlock(&exited.lock)
	if mp == nil {
		mp = &new(mPadded).m
	}
	return mp
}

// newgrecord returns a zeroed g.
func newgrecord() *g {
	lock(&exited.lock)
	gp := exited.g.pop()
	unlock(&exited.lock)
	if gp == nil {
		return new(g)
	}
	gp.schedlink = 0
	return gp
}

// recyclem makes the m of a thread that has exited, and its g0, available for
// a new thread. The m must no longer be on allm or sched.freem.
//
// Others may still have a pointer to the m, and access it while it is cleared
// or belongs to a new thread:
//
//   - A walk over allm that began earlier. All those that can run at the same
//     time hold sched.lock if nogc is set.
//   - The tracer, which has its own list of all Ms. The m keeps its trace state,
//     with which it is on that list.
//   - A thread that is about to preempt the m (see suspendG and retake). It may
//     send a signal to the new thread, which ignores it. If there is no new
//     thread yet, the signal gets lost, which mstart1 and needm take care of.
//     So that suspendG does not mistake the new thread for the old one, to
//     which it has already sent a signal, preemptGen does not repeat.
//   - A P whose oldm it was. That is only a hint, and mgetSpecific checks
//     whether the M is idle.
//   - A thread that has woken up the m through its note or semaphore, and calls
//     futexwakeup last. Every sleeper expects spurious wakeups.
//
// A dead m is not on a list of waiters or idle Ms, and no goroutine is locked
// to it.
func recyclem(mp *m) {
	assertLockHeld(&sched.lock)
	if GOOS != "linux" {
		return
	}
	recycleg(&mp.g0)

	self, profStack, lockStack, cgoCallers := mp.self, mp.profStack, mp.mLockProfile.stack, mp.cgoCallers
	preemptGen := mp.preemptGen.Load()
	const start, end = unsafe.Offsetof(mp.trace), unsafe.Offsetof(mp.trace) + unsafe.Sizeof(mp.trace)
	memclrNoHeapPointers(unsafe.Pointer(mp), start)
	memclrNoHeapPointers(add(unsafe.Pointer(mp), end), unsafe.Sizeof(*mp)-end)
	mp.self, mp.profStack, mp.mLockProfile.stack, mp.cgoCallers = self, profStack, lockStack, cgoCallers
	mp.preemptGen.Store(preemptGen + 1)

	lock(&exited.lock)
	mp.freelink = exited.m
	exited.m = mp
	unlock(&exited.lock)
}

// NumCgoCall returns the number of cgo calls made by the current process.
func NumCgoCall() int64 {
	n := int64(atomic.Load64(&ncgocall))
	lock(&sched.lock) // See recyclem.
	for mp := allm; mp != nil; mp = mp.alllink {
		n += int64(mp.ncgocall)
	}
	unlock(&sched.lock)
	return n
}

// recycleg clears *gpp, which must be the g0 or gsignal of a thread that no
// longer uses it, and makes the g available. Its stack must have been freed.
func recycleg(gpp **g) {
	gp := *gpp
	// A call into the VDSO by lock stores the current g on the stack of
	// gsignal, so clear the pointer first. See mexit.
	*gpp = nil
	if GOOS != "linux" {
		return
	}
	*gp = g{}
	lock(&exited.lock)
	exited.g.push(gp)
	unlock(&exited.lock)
}
