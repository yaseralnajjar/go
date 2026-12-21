// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/link/internal/loader"
	"cmd/link/internal/sym"
)

// A direct-entry program can link the dormant scheduler branch in
// either file suspension point. Only the scheduler enables that branch.
// Apply the same private call checks to Park and gogo on every entry.
func (ctxt *Link) ownershipCanPark() bool {
	if ownershipUserStacks() {
		return true
	}
	for _, name := range [...]string{"runtime.ownershipWaitFile", "runtime.ownershipEndFile"} {
		s := ctxt.loader.Lookup(name, sym.SymVerABIInternal)
		if s != 0 && ctxt.loader.AttrReachable(s) {
			return true
		}
	}
	return false
}

// ownershipPaths checks direct calls to private runtime operations in
// relocation order. Each reachable caller must consume its whole list.
type ownershipPaths struct {
	ldr     *loader.Loader
	kind    string
	private map[loader.Sym]bool
	calls   map[loader.Sym][]loader.Sym
}

func (ctxt *Link) ownershipPaths(kind string) ownershipPaths {
	return ownershipPaths{ldr: ctxt.loader, kind: kind, private: make(map[loader.Sym]bool), calls: make(map[loader.Sym][]loader.Sym)}
}

func (p ownershipPaths) add(caller string, targets ...string) {
	ldr := p.ldr
	fn := ldr.Lookup(caller, sym.SymVerABIInternal)
	for _, name := range targets {
		abi := sym.SymVerABIInternal
		if name == "runtime.rt_sigaction" {
			abi = sym.SymVerABI0
		}
		target := ldr.Lookup(name, abi)
		if target != 0 && name != "runtime.ownershipPark" {
			p.private[target] = true
		}
		if fn != 0 && ldr.AttrReachable(fn) {
			if target == 0 {
				Exitf("ownership: missing %s operation %s in %s", p.kind, name, caller)
			}
			p.calls[fn] = append(p.calls[fn], target)
		}
	}
}

func (p ownershipPaths) finish() {
	for fn, remaining := range p.calls {
		if len(remaining) > 0 {
			Exitf("ownership: missing %s operation %s in %s", p.kind, p.ldr.SymName(remaining[0]), p.ldr.SymName(fn))
		}
	}
}

// Check the exact sequence of file runtime calls in each reachable
// wrapper. The raw operations must follow the wait and pass through the
// result check. checkOwnershipGoroutine separately excludes workers,
// including calls through imported wrappers.
func (ctxt *Link) ownershipFilePaths() ownershipPaths {
	p := ctxt.ownershipPaths("file")
	p.add("syscall.Read", "runtime.ownershipReadFD")
	p.add("syscall.Write", "runtime.ownershipWriteFD")
	p.add("syscall.errnoText", "runtime.ownershipErrnoText")
	p.add("runtime.ownershipReadFD", "runtime.ownershipWaitFile", "runtime.ownershipSysRead", "runtime.ownershipEndFile", "runtime.ownershipFileResult")
	p.add("runtime.ownershipWriteFD", "runtime.ownershipWaitFile", "runtime.rt_sigaction", "runtime.ownershipSysWrite", "runtime.ownershipEndFile", "runtime.ownershipFileResult")
	p.add("runtime.ownershipErrnoText", "runtime.ownershipFileResult")
	p.add("runtime.ownershipWaitFile", "runtime.ownershipPark")
	p.add("runtime.ownershipEndFile", "runtime.ownershipPark")
	return p
}

// Clock access is private to the checked delay and timer transitions.
// The scheduler can wait for a deadline, but the blocking time.Sleep
// wrapper must never run while another goroutine can make progress.
func (ctxt *Link) ownershipTimerPaths() ownershipPaths {
	p := ctxt.ownershipPaths("timer")
	p.add("time.Sleep", "runtime.ownershipDelay")
	p.add("runtime.ownershipDelay", "runtime.ownershipNow", "runtime.ownershipWaitUntil")
	p.add("runtime.ownershipNow", "runtime.ownershipClock")
	p.add("runtime.ownershipFileReady", "runtime.ownershipNow")
	p.add("runtime.ownershipWaitUntil", "runtime.ownershipClockSleep")
	p.add("runtime.ownershipSleep", "runtime.ownershipNow", "runtime.ownershipSetTimer")
	p.add("runtime.ownershipSchedule", "runtime.ownershipWakeTimers")
	p.add("runtime.ownershipWakeTimers", "runtime.ownershipWaitUntil", "runtime.ownershipNow", "runtime.ownershipPopTimer")
	return p
}

func (f ownershipPaths) consume(from, to loader.Sym) bool {
	want := f.calls[from]
	if len(want) == 0 || want[0] != to {
		return false
	}
	f.calls[from] = want[1:]
	return true
}
