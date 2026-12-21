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
}

func (ctxt *Link) ownershipGlobals(args, env ownershipTable) ownershipGlobals {
	g := ownershipGlobals{
		args:    args.header,
		env:     env.header,
		init:    make(map[loader.Sym]bool),
		reads:   make(map[loader.Sym]map[loader.Sym]bool),
		mutable: make(map[loader.Sym]bool),
	}
	for _, fn := range ctxt.ownershipInitTargets {
		g.init[fn] = true
	}
	return g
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
		if x == 0 || r.Off() < 0 || int64(r.Off()) >= ldr.SymSize(from) || r.Add() != 0 || r.Siz() != 0 || r.Weak() || reads[x] ||
			!ldr.SymType(from).IsText() || ldr.IsFromAssembly(from) || unit == nil || !unit.Lib.Ownership ||
			ldr.SymUnit(x) == nil || !ldr.SymUnit(x).Lib.Ownership ||
			(ldr.SymType(x) != sym.SNOPTRBSS && !ldr.SymType(x).IsNOPTRDATA()) {
			Exitf("ownership: invalid package read in %s", ldr.SymName(from))
		}
		refs := ldr.Relocs(x)
		if refs.Count() != 0 {
			Exitf("ownership: package read requires pointer-free storage in %s", ldr.SymName(from))
		}
		if reads == nil {
			reads = make(map[loader.Sym]bool)
		}
		reads[x] = true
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
		if g.init[from] || !ldr.SymType(x).IsData() {
			continue
		}
		// The process headers are published and retired by the
		// verified startup sequence. Their read-only uses can coexist
		// with certified globals. They never certify another symbol
		// or permit a reference to the private startup slots.
		table := x == g.args || x == g.env
		if !reads[x] && !table || r.Type() != objabi.R_PCREL || r.Siz() != 4 || r.Weak() {
			g.mutable[x] = true
			eligible = false
		}
	}
	if eligible {
		g.reads[from] = reads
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
