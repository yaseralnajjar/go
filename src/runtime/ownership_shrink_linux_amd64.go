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

// Like shrinkstack, shrink only below one quarter occupancy. Include
// enough space below the saved SP for the entire unchecked call chain,
// even if the continuation returns without another recursion check.
// Retain a second such interval to avoid alternating growth and shrink.
//
//go:nosplit
func ownershipStackRetain(size, used uintptr, budget ownershipStackBudget) uintptr {
	const page = ownershipabi.StackPageSize
	if budget.step == 0 || used >= size/4 {
		return size
	}
	spare := max(budget.initial, budget.step)
	if spare >= size/4-used {
		return size
	}
	return (2*(used+spare) + page - 1) &^ (page - 1)
}

// Larger stacks must pass through the scheduler before a blocking
// call so it can return unused pages even during sustained I/O.
const ownershipTrimThreshold = 4 * ownershipabi.StackSize

// If a runnable G quickly regrows a trimmed stack, keep the pages
// through a burst of recursive work. Count only large-stack dispatches.
// A blocking wait can last indefinitely and bypasses this delay.
const ownershipTrimDelay = 1024

// Only the scheduler can trim a detached continuation. The live suffix
// stays at the same address, including any interior pointers. Protect
// the unused pages before advising Linux that it can reclaim them.
// Future recursion reopens pages through ownershipStackCheck.
// Report an attempt even if protection fails. A persistent system
// error should not cause another syscall at every runnable yield.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipShrinkStack(gp *g) bool {
	budget := ownershipStackSizes.worker
	if gp == &ownershipMainG {
		budget = ownershipStackSizes.main
	}
	if budget.step == 0 {
		return false
	}
	lo, hi, sp := gp.stack.lo, gp.stack.hi, gp.sched.sp
	if getg() != getg().m.g0 || gp.m != nil || sp < lo || sp > hi || hi-lo > ownershipabi.MaxStackGrowth {
		ownershipFatal()
	}
	size := hi - lo
	keep := ownershipStackRetain(size, hi-sp, budget)
	base := unsafe.Pointer(lo)
	if keep == size {
		return false
	}
	if !ownershipProtectStack(base, size-keep) {
		return true
	}
	// A descriptor wait can return immediately and start another
	// descent. As in sysUnusedOS, let Linux reclaim these pages under
	// pressure. They are already inaccessible and regrowth cannot rely
	// on their contents. Bound the lazy range relative to the stack
	// top so that successive trims cannot accumulate a larger range.
	const limit = 2 * ownershipabi.MinStackGrowth
	lazy := size <= limit && atomic.Load(ownershipStatus(gp)) == _Gsyscall
	if !lazy || madvise(base, size-keep, _MADV_FREE) != 0 {
		madvise(base, size-keep, _MADV_DONTNEED)
	}
	gp.stack.lo = hi - keep
	gp.stackguard0 = gp.stack.lo + stackGuard
	gp.stackguard1 = gp.stack.lo + budget.step
	return true
}
