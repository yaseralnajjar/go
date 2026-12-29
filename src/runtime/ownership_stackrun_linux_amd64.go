// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"unsafe"
)

// The scheduler alone manages these ranges. A slot always starts with
// an inaccessible guard. Take slots in address order, then coalesce
// adjacent retired slots in either order, even across reservations.
// An unstarted worker can take a cleared slot from a retired range.
// The joined-loop stack cache is independent of these reservations.
const (
	ownershipStackStride   = 2 * ownershipabi.StackSize
	ownershipStackRunBytes = ownershipabi.InlineWorkers * ownershipStackStride
)

type ownershipStackRun struct {
	queued             uint64 // launches still waiting for their first dispatch
	wide               bool   // at least one reservation succeeded in this group
	stream             bool   // a worker in this group launched from a loop
	next               *notInHeap
	unused             uintptr // inaccessible bytes beginning at next
	retired, alternate ownershipStackRange
}

type ownershipStackRange struct{ base, size uintptr }

// popRetired returns the high address of a detached stack or zero.
// Each unopened slot still needs a launch. Only launches beyond
// that tail can use a retired stack. The guard stays closed.
//
//go:nosplit
//go:noinline
func (r *ownershipStackRun) popRetired(stride uintptr) uintptr {
	if r.retired.size == 0 || r.queued <= uint64(r.unused/ownershipStackStride) {
		return 0
	}
	s := &r.retired
	if !r.wide && !r.stream || stride < ownershipStackStride || s.base == 0 || s.base%ownershipabi.StackPageSize != 0 ||
		s.size > ownershipStackRunBytes || s.size%stride != 0 || s.base > ^uintptr(0)-s.size {
		ownershipFatal()
	}
	hi := s.base + s.size
	s.size -= stride
	if s.size == 0 {
		r.retired = r.alternate
		r.alternate = ownershipStackRange{}
	}
	return hi
}

// Start grouping stacks once a full run is queued. On the last
// partial run, reserve only the slots with a pending launch. Under
// address-space pressure the caller can still map one stack at a time.
// Opening one slot must not grant access to either adjacent guard.
//
//go:nosplit
//go:noinline
func ownershipTakeFixedStack(r *ownershipStackRun, stride uintptr) unsafe.Pointer {
	if hi := r.popRetired(stride); hi != 0 {
		return ownershipClearFixedStack(hi)
	}
	// Only minimum-size stacks use bulk reservations. Larger fixed
	// stacks share the retirement ranges and their byte budget.
	if stride != ownershipStackStride {
		return nil
	}
	if r.unused == 0 {
		size := uintptr(ownershipStackRunBytes)
		if r.queued < ownershipabi.InlineWorkers {
			if !r.wide || r.queued < 2 {
				return nil
			}
			size = uintptr(r.queued) * ownershipStackStride
		}
		base := ownershipReserveStack(size)
		if base == nil {
			ownershipFlushStacks(r, false)
			return nil
		}
		r.next, r.unused, r.wide = (*notInHeap)(base), size, true
	}
	if r.next == nil || r.unused > ownershipStackRunBytes || r.unused%ownershipStackStride != 0 {
		ownershipFatal()
	}
	usable := unsafe.Add(unsafe.Pointer(r.next), ownershipabi.StackSize)
	if !ownershipOpenStack(uintptr(usable), ownershipabi.StackSize) {
		ownershipFatal()
	}
	r.unused -= ownershipStackStride
	r.next = nil
	if r.unused != 0 {
		r.next = (*notInHeap)(unsafe.Add(usable, ownershipabi.StackSize))
	}
	return usable
}

// Workers have already dropped their owners and detached from the M.
// Parents and children can exit in alternating order from two disjoint
// reservations. Coalesce each sequence independently, retaining at most
// InlineWorkers stacks in total. Never unmap a gap between sequences.
//
//go:nosplit
//go:noinline
func ownershipRetireFixedStack(r *ownershipStackRun, base, stride uintptr) {
	if r.retired.size != 0 && r.retired.size+r.alternate.size+stride <= ownershipStackRunBytes {
		if r.retired.extend(base, stride) || r.alternate.extend(base, stride) {
			return
		}
		// A long run followed by a disjoint slot usually marks a new
		// reservation. Flush at that boundary so the next run can
		// reach full size. Interleaving starts with two single slots.
		if r.retired.size == stride && r.alternate.size == 0 {
			r.alternate = ownershipStackRange{base, stride}
			return
		}
	}
	ownershipFlushStacks(r, false)
	r.retired = ownershipStackRange{base, stride}
}

//go:nosplit
func (s *ownershipStackRange) extend(base, stride uintptr) bool {
	if stride < ownershipStackStride || stride > ownershipStackRunBytes || s.size == 0 || s.size > ownershipStackRunBytes-stride || s.size%stride != 0 ||
		(base|s.base)%ownershipabi.StackPageSize != 0 || base > ^uintptr(0)-stride || s.base > ^uintptr(0)-s.size {
		return false
	}
	if base+stride == s.base {
		s.base = base
	} else if s.base+s.size != base {
		return false
	}
	s.size += stride
	return true
}

// An early exit can leave a tail of slots that were never opened.
// Retire it only after the scheduler has stopped starting workers.
//
//go:nosplit
//go:noinline
func ownershipFlushStacks(r *ownershipStackRun, shutdown bool) {
	if s := r.retired; s.size != 0 {
		ownershipUnmap(s.base, s.size)
		r.retired = ownershipStackRange{}
	}
	if s := r.alternate; s.size != 0 {
		ownershipUnmap(s.base, s.size)
		r.alternate = ownershipStackRange{}
	}
	if shutdown && r.unused != 0 {
		ownershipUnmap(uintptr(unsafe.Pointer(r.next)), r.unused)
		r.next, r.unused = nil, 0
	}
}
