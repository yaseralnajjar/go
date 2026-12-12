// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

var OwnershipAlloc = ownershipAlloc
var OwnershipFree = ownershipFree

func OwnershipPoolBits() (cells, pages uint64) {
	return ownershipUsed.Load(), ownershipPagesUsed.Load()
}

func OwnershipTestStackSize() uintptr {
	s := getg().stack
	return s.hi - s.lo
}

// OwnershipTestStack is a detached G. Tests never put it on a run queue.
type OwnershipTestStack struct{ gp g }

func (s *OwnershipTestStack) Alloc() []byte {
	var base unsafe.Pointer
	systemstack(func() { base = ownershipStackAlloc(&s.gp) })
	return unsafe.Slice((*byte)(base), s.gp.stack.hi-s.gp.stack.lo)
}

func (s *OwnershipTestStack) Free() {
	systemstack(func() { ownershipStackFree(&s.gp) })
}

func (s *OwnershipTestStack) Retired() bool {
	gp := &s.gp
	return gp.stack == (stack{}) && gp.stackguard0 == 0 && gp.stackguard1 == 0 &&
		gp.stktopsp == 0 && gp.sched == (gobuf{})
}

// Model a withdrawn saved context. None of its registers may survive
// retirement and be restored on the next use of the descriptor.
func (s *OwnershipTestStack) SaveContext() {
	gp := &s.gp
	gp.stktopsp = gp.stack.hi - unsafe.Sizeof(uintptr(0))
	gp.sched = gobuf{sp: gp.stktopsp, bp: gp.stktopsp, pc: 1, lr: 1, g: gp.guintptr()}
}

// Exercise invalid transitions in a subprocess. The descriptor stays
// private to the test and never becomes runnable.
func (s *OwnershipTestStack) InvalidLifetime(kind string, data []byte) {
	gp := &s.gp
	switch kind {
	case "allocate twice":
		s.Alloc()
		return
	case "release twice":
		s.Free()
	case "stale sp", "stale pc", "stale g", "stale ctxt", "stale lr", "stale bp":
		s.Free()
		switch kind {
		case "stale sp":
			gp.sched.sp = 1
		case "stale pc":
			gp.sched.pc = 1
		case "stale g":
			gp.sched.g = gp.guintptr()
		case "stale ctxt":
			gp.sched.ctxt = unsafe.Pointer(s)
		case "stale lr":
			gp.sched.lr = 1
		case "stale bp":
			gp.sched.bp = 1
		}
		s.Alloc()
		return
	case "allocate on user stack":
		s.Free()
		ownershipStackAlloc(gp)
		return
	case "allocate attached":
		s.Free()
		systemstack(func() {
			gp.m = getg().m
			ownershipStackAlloc(gp)
		})
		return
	case "live context":
		gp.sched.ctxt = unsafe.Pointer(s)
	case "attached":
		systemstack(func() {
			gp.m = getg().m
			ownershipStackFree(gp)
		})
		return
	case "user stack":
		ownershipStackFree(gp)
		return
	case "waiting":
		gp.waiting = new(sudog)
	case "linked":
		gp.schedlink = gp.guintptr()
	case "deferred call":
		gp._defer = new(_defer)
	case "panic frame":
		// Panic records live on the goroutine's own stack.
		gp._panic = (*_panic)(unsafe.Pointer(unsafe.SliceData(data)))
	case "pending value":
		gp.param = unsafe.Pointer(s)
	case "syscall stack":
		gp.syscallsp = gp.stack.lo
	case "syscall frame":
		gp.syscallbp = gp.stack.lo
	case "wrong extent":
		gp.stack.hi--
	default:
		panic("unknown ownership stack test")
	}
	s.Free()
}
