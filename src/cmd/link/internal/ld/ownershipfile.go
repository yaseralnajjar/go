// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/link/internal/loader"
	"cmd/link/internal/sym"
)

// A direct-entry program can link the dormant scheduler branch in
// ownershipWaitFile. Only the worker scheduler can enable that branch.
// Apply the same private call checks to Park and gogo on every entry.
func (ctxt *Link) ownershipCanPark() bool {
	wait := ctxt.loader.Lookup("runtime.ownershipWaitFile", sym.SymVerABIInternal)
	return ownershipUserStacks() || wait != 0 && ctxt.loader.AttrReachable(wait)
}

// Check the exact sequence of file runtime calls in each reachable
// wrapper. The raw operations must follow the wait and pass through the
// result check. checkOwnershipGoroutine separately excludes workers,
// including calls through imported wrappers.
type ownershipFiles struct {
	private map[loader.Sym]bool
	calls   map[loader.Sym][]loader.Sym
}

func (ctxt *Link) ownershipFilePaths() ownershipFiles {
	ldr := ctxt.loader
	files := ownershipFiles{make(map[loader.Sym]bool), make(map[loader.Sym][]loader.Sym)}
	park := ldr.Lookup("runtime.ownershipPark", sym.SymVerABIInternal)
	add := func(caller string, targets ...string) {
		fn := ldr.Lookup(caller, sym.SymVerABIInternal)
		for _, name := range targets {
			abi := sym.SymVerABIInternal
			if name == "runtime.rt_sigaction" {
				abi = sym.SymVerABI0
			}
			target := ldr.Lookup(name, abi)
			if target != 0 && target != park {
				files.private[target] = true
			}
			if fn != 0 && ldr.AttrReachable(fn) {
				if target == 0 {
					Exitf("ownership: missing file operation %s in %s", name, caller)
				}
				files.calls[fn] = append(files.calls[fn], target)
			}
		}
	}
	add("syscall.Read", "runtime.ownershipReadFD")
	add("syscall.Write", "runtime.ownershipWriteFD")
	add("syscall.errnoText", "runtime.ownershipErrnoText")
	add("runtime.ownershipReadFD", "runtime.ownershipWaitFile", "runtime.ownershipSysRead", "runtime.ownershipFileResult")
	add("runtime.ownershipWriteFD", "runtime.ownershipWaitFile", "runtime.rt_sigaction", "runtime.ownershipSysWrite", "runtime.ownershipFileResult")
	add("runtime.ownershipErrnoText", "runtime.ownershipFileResult")
	add("runtime.ownershipWaitFile", "runtime.ownershipPark")
	return files
}

func (f ownershipFiles) consume(from, to loader.Sym) bool {
	want := f.calls[from]
	if len(want) == 0 || want[0] != to {
		return false
	}
	f.calls[from] = want[1:]
	return true
}
