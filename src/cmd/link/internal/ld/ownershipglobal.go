// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/internal/objabi"
	"cmd/link/internal/loader"
	"cmd/link/internal/sym"
)

// An exported variable may have writers in any package. A checked
// function can read it from a worker only if all live references after
// startup have a read certificate for that same variable. An unmarked
// reference anywhere excludes the storage, including from other readers.
type ownershipGlobals struct {
	args, env loader.Sym
	init      map[loader.Sym]bool
	reads     map[loader.Sym]map[loader.Sym]bool
	mutable   map[loader.Sym]bool
	records   map[loader.Sym]loader.Sym
	incoming  map[loader.Sym]recordRefs
}

type recordRefs struct {
	count       int
	uncertified bool
}

func (ctxt *Link) ownershipGlobals(args, env ownershipTable) ownershipGlobals {
	g := ownershipGlobals{
		args:     args.header,
		env:      env.header,
		init:     make(map[loader.Sym]bool),
		reads:    make(map[loader.Sym]map[loader.Sym]bool),
		mutable:  make(map[loader.Sym]bool),
		records:  make(map[loader.Sym]loader.Sym),
		incoming: make(map[loader.Sym]recordRefs),
	}
	for _, fn := range ctxt.ownershipInitTargets {
		g.init[fn] = true
	}
	return g
}

// A positive read addend denotes a single static pointer. Require an
// exact address, with no interior offset or secondary relocation. The
// record and its pointer must come from the same checked source unit.
func ownershipReadStorage(ldr *loader.Loader, x loader.Sym, size int64) bool {
	if size < 0 {
		return false
	}
	if size > 0 {
		if !ldr.SymType(x).IsDATA() || ldr.SymSize(x) != 8 {
			return false
		}
		refs := ldr.Relocs(x)
		if refs.Count() != 1 {
			return false
		}
		r := refs.At(0)
		target := r.Sym()
		if target == 0 || r.Type() != objabi.R_ADDR || r.Siz() != 8 || r.Off() != 0 || r.Add() != 0 || r.Weak() ||
			ldr.SymUnit(target) != ldr.SymUnit(x) || ldr.SymSize(target) != size || !ldr.AttrReachable(target) {
			return false
		}
		x = target
	}
	refs := ldr.Relocs(x)
	return (ldr.SymType(x) == sym.SNOPTRBSS || ldr.SymType(x).IsNOPTRDATA()) && refs.Count() == 0
}

// Inspect actual relocations independently of the compiler's choice of
// candidates. A missing certificate must narrow admission, even when
// another variable in the same function has a valid certificate.
func (g ownershipGlobals) inspect(ldr *loader.Loader, from loader.Sym, rs loader.Relocs) {
	var reads map[loader.Sym]bool
	for i := 0; i < rs.Count(); i++ {
		r := rs.At(i)
		if r.Type() != objabi.R_OWNERSHIPREAD {
			continue
		}
		x := r.Sym()
		unit := ldr.SymUnit(from)
		// The x86 assembler can advance an offset at PC zero when
		// inserting instruction prefixes. This fact covers the body.
		if x == 0 || r.Off() < 0 || int64(r.Off()) >= ldr.SymSize(from) || r.Siz() != 0 || r.Weak() || reads[x] ||
			!ldr.SymType(from).IsText() || ldr.IsFromAssembly(from) || unit == nil || !unit.Lib.Ownership ||
			ldr.SymUnit(x) == nil || !ldr.SymUnit(x).Lib.Ownership ||
			!ownershipReadStorage(ldr, x, r.Add()) {
			Exitf("ownership: invalid package read in %s", ldr.SymName(from))
		}
		if reads == nil {
			reads = make(map[loader.Sym]bool)
		}
		reads[x] = true
		if r.Add() != 0 {
			refs := ldr.Relocs(x)
			g.records[x] = refs.At(0).Sym()
		}
	}
	// Only entries on the checked startup list can initialize storage.
	// They must not be callable again through an ordinary code path.
	eligible := len(reads) != 0 && !g.init[from]
	for i := 0; i < rs.Count(); i++ {
		r := rs.At(i)
		x := r.Sym()
		if x == 0 || r.Type() == objabi.R_OWNERSHIPREAD {
			continue
		}
		if g.init[x] && ldr.SymType(from).IsText() {
			Exitf("ownership: %s may not call a package initializer directly", ldr.SymName(from))
		}
		if !ldr.SymType(x).IsData() {
			continue
		}
		direct := r.Type() == objabi.R_PCREL && r.Siz() == 4 && !r.Weak()
		refs := g.incoming[x]
		refs.count++
		if !reads[x] || !direct || r.Add() != 0 {
			refs.uncertified = true
		}
		g.incoming[x] = refs
		if g.init[from] {
			continue
		}
		// The process headers are published and retired by the
		// verified startup sequence. Their read-only uses can coexist
		// with certified globals. They never certify another symbol
		// or permit a reference to the private startup slots.
		table := x == g.args || x == g.env || ownershipCPURead(ldr, r)
		if !reads[x] && !table || !direct {
			g.mutable[x] = true
			eligible = false
		}
	}
	if eligible {
		g.reads[from] = reads
	}
}

// A static record is fully initialized in data. Even startup code must
// use the published pointer, and the pointer must be the only reference
// to the backing symbol. Check after visiting all reachable relocations.
func (g ownershipGlobals) checkRecords(ldr *loader.Loader) {
	for x, target := range g.records {
		if g.incoming[x].uncertified || g.incoming[target].count != 1 {
			Exitf("ownership: unverified reference to static record %s", ldr.SymName(x))
		}
	}
}

func (g ownershipGlobals) published(fn loader.Sym) bool {
	reads := g.reads[fn]
	for x := range reads {
		if g.mutable[x] {
			return false
		}
	}
	return len(reads) != 0
}
