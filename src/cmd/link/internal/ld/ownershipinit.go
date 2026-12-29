// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/internal/objabi"
	"cmd/link/internal/loader"
	"cmd/link/internal/sym"
)

// prepareOwnershipInits uses the standard init task scheduler. Each entry
// in an initTask is already a PC suitable for a zero-capture function
// descriptor. Point the runner's slice at those entries. Freeze the same
// set of possible calls for stack checking before choosing an entry stack.
func (ctxt *Link) prepareOwnershipInits() {
	ldr := ctxt.loader
	schedule := ctxt.inittaskSym([]string{"main..inittask"}, "go:ownership.inittasks")
	if schedule == 0 {
		return
	}
	runner := ldr.Lookup("runtime.ownershipRunInits", sym.SymVerABIInternal)
	header := ldr.Lookup("runtime.ownershipInits", 0)
	main := ldr.Lookup("main.main", sym.SymVerABIInternal)
	const ptrSize = 8 // checked linux/amd64
	var tasks []loader.Sym
	rs := ldr.Relocs(schedule)
	for i := 0; i < rs.Count(); i++ {
		tasks = append(tasks, rs.At(i).Sym())
	}
	if main == 0 || runner == 0 || header == 0 {
		if len(tasks) == 0 {
			return
		}
		Exitf("ownership: missing package initialization entry")
	}
	calls := 0
	rs = ldr.Relocs(main)
	for i := 0; i < rs.Count(); i++ {
		if r := rs.At(i); r.Sym() == runner && ctxt.ownershipCall(main, r) {
			calls++
		}
	}
	if calls == 0 && len(tasks) == 0 {
		return
	}
	rs = ldr.Relocs(header)
	if ldr.SymSize(header) != 3*ptrSize || rs.Count() != 0 || ldr.SymType(header) != sym.SBSS {
		Exitf("ownership: invalid initializer slice")
	}
	if calls != 1 {
		Exitf("ownership: main requires one package initialization call")
	}
	ctxt.ownershipInitRunner = runner
	if len(tasks) == 0 {
		return
	}
	table := ldr.MakeSymbolBuilder("go:ownership.initfuncs")
	table.SetType(sym.SRODATA)
	for _, task := range tasks {
		unit := ldr.SymUnit(task)
		data := ldr.Data(task)
		if unit == nil || !unit.Lib.Ownership || len(data) < 8 || ctxt.Arch.ByteOrder.Uint32(data[:4]) != 0 {
			Exitf("ownership: invalid package initialization task %s", ldr.SymName(task))
		}
		count := int(ctxt.Arch.ByteOrder.Uint32(data[4:8]))
		if count == 0 || int64(8+count*ptrSize) != ldr.SymSize(task) {
			Exitf("ownership: invalid package initializer count in %s", ldr.SymName(task))
		}
		n := 0
		rs := ldr.Relocs(task)
		for i := 0; i < rs.Count(); i++ {
			r := rs.At(i)
			if r.Type() == objabi.R_INITORDER {
				continue
			}
			fn := r.Sym()
			off := 8 + n*ptrSize
			if r.Type() != objabi.R_ADDR || r.Siz() != ptrSize || int(r.Off()) != off || r.Add() != 0 || fn == 0 ||
				ldr.SymUnit(fn) != unit || !ldr.SymType(fn).IsText() || ldr.IsFromAssembly(fn) || ldr.SymVersion(fn) != sym.SymVerABIInternal {
				Exitf("ownership: invalid initializer in %s", ldr.SymName(task))
			}
			table.AddAddrPlus(ctxt.Arch, task, int64(off))
			ctxt.ownershipInitTargets = append(ctxt.ownershipInitTargets, fn)
			n++
		}
		if n != count {
			Exitf("ownership: incomplete initializer list in %s", ldr.SymName(task))
		}
	}
	sb := ldr.MakeSymbolUpdater(header)
	sb.SetSize(0)
	sb.SetType(sym.SNOPTRDATA)
	sb.AddAddr(ctxt.Arch, table.Sym())
	sb.AddUint(ctxt.Arch, uint64(len(ctxt.ownershipInitTargets)))
	sb.AddUint(ctxt.Arch, uint64(len(ctxt.ownershipInitTargets)))
}

// A process table has a private slot used by startup and a public
// slice header that checked packages may only read. Either table
// may be absent after dead-code elimination.
type ownershipTable struct {
	slot, header loader.Sym
}

// Bind after dead-code elimination. Only a reachable declaration needs
// a table. Both ends of the new relocation must already be live.
func (ctxt *Link) bindOwnershipTable(name, slot string) ownershipTable {
	ldr := ctxt.loader
	target := ldr.Lookup(slot, 0)
	args := ldr.Lookup(name, 0)
	check := func(s loader.Sym, pkg string, size int64) {
		if s == 0 {
			Exitf("ownership: missing %s argument storage", pkg)
		}
		unit := ldr.SymUnit(s)
		rs := ldr.Relocs(s)
		if !ldr.AttrReachable(s) || unit == nil || unit.Lib.Pkg != pkg || (pkg == "os" && !unit.Lib.Ownership) ||
			ldr.SymSize(s) != size || ldr.SymType(s) != sym.SBSS || rs.Count() != 0 {
			Exitf("ownership: invalid %s argument storage", pkg)
		}
	}
	check(target, "runtime", 8)
	if args == 0 || !ldr.AttrReachable(args) {
		return ownershipTable{slot: target}
	}
	check(args, "os", 24)
	sb := ldr.MakeSymbolUpdater(target)
	sb.SetSize(0)
	sb.SetType(sym.SNOPTRDATA)
	sb.AddAddr(ctxt.Arch, args)
	return ownershipTable{slot: target, header: args}
}
