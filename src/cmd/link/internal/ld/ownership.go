// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/internal/objabi"
	"cmd/link/internal/loader"
	"cmd/link/internal/sym"
	"internal/buildcfg"
)

const ownershipEntry = "_rt0_amd64_linux_ownership"

func (ctxt *Link) selectOwnershipEntry() {
	main := ctxt.LibraryByPkg["main"]
	for _, lib := range ctxt.Library {
		if !lib.Ownership {
			continue
		}
		if main == nil || !main.Ownership {
			Exitf("ownership: checked package %s requires a checked main", lib.Pkg)
		}
		for _, dep := range lib.Imports {
			if !dep.Ownership {
				Exitf("ownership: %s requires checked import %s", lib.Pkg, dep.Pkg)
			}
		}
	}
	if main == nil || !main.Ownership {
		if *flagEntrySymbol == ownershipEntry {
			Exitf("ownership entry requires a checked main")
		}
		return
	}
	if buildcfg.GOOS != "linux" || buildcfg.GOARCH != "amd64" || buildcfg.GOAMD64 != 1 ||
		ctxt.LinkMode != LinkInternal || ctxt.BuildMode != BuildModeExe ||
		ctxt.linkShared || *flagEntrySymbol != "_rt0_amd64_linux" {
		Exitf("ownership requires an internally linked linux/amd64 (v1) executable with the default entry")
	}
	ldr := ctxt.loader
	entry := ldr.Lookup(ownershipEntry, sym.SymVerABI0)
	if entry == 0 || !ldr.SymType(entry).IsText() || !ldr.IsFromAssembly(entry) ||
		ldr.SymUnit(entry) == nil || ldr.SymUnit(entry).Lib.Pkg != "runtime" {
		Exitf("ownership: checked executable requires the ownership runtime; use go build -ownership")
	}
	ctxt.ownership = true
	*flagEntrySymbol = ownershipEntry
}

// Check the executable code reachable after dead-code elimination. Prefer
// reporting the edge from checked code that introduced a runtime dependency.
func (ctxt *Link) checkOwnershipText() {
	ldr := ctxt.loader
	entry := ldr.Lookup(ownershipEntry, sym.SymVerABI0)
	settls := ldr.Lookup("runtime.settls", sym.SymVerABI0)
	g0 := ldr.Lookup("runtime.g0", 0)
	m0 := ldr.Lookup("runtime.m0", 0)
	var unsupported loader.Sym
	for i := 1; i < ldr.NDef(); i++ {
		s := loader.Sym(i)
		// Debug descriptions can name bootstrap globals. They are not
		// mapped into the running program.
		if !ldr.AttrReachable(s) || ldr.SymType(s).IsDWARF() {
			continue
		}
		isText := ldr.SymType(s).IsText()
		if isText {
			if !ctxt.ownershipTextOK(s) {
				unsupported = s
				continue
			}
			if !ldr.IsNoSplit(s) {
				Exitf("ownership: reachable function %s requires a split stack", ldr.SymName(s))
			}
		}
		relocs := ldr.Relocs(s)
		for j := 0; j < relocs.Count(); j++ {
			r := relocs.At(j)
			if isText && r.Type() == objabi.R_CALLIND {
				Exitf("ownership: %s requires an indirect call", ldr.SymName(s))
			}
			target := r.Sym()
			if target == 0 {
				continue
			}
			if s != entry && (target == settls || target == g0 || target == m0) {
				Exitf("ownership: %s requires bootstrap-only symbol %s", ldr.SymName(s), ldr.SymName(target))
			}
			if isText && ldr.AttrReachable(target) && ldr.SymType(target).IsText() && !ctxt.ownershipTextOK(target) {
				Exitf("ownership: %s requires unsupported function %s", ldr.SymName(s), ldr.SymName(target))
			}
		}
	}
	if unsupported != 0 {
		Exitf("ownership: generated code requires unsupported function %s", ldr.SymName(unsupported))
	}
}

func (ctxt *Link) ownershipTextOK(s loader.Sym) bool {
	ldr := ctxt.loader
	// Linker updates can materialize object symbols in external payloads.
	// SymUnit follows their original object, irrespective of representation.
	unit := ldr.SymUnit(s)
	if unit == nil {
		return false
	}
	if unit.Lib.Ownership {
		return !ldr.IsFromAssembly(s)
	}
	if unit.Lib.Pkg != "runtime" {
		return false
	}
	switch ldr.SymName(s) {
	case "runtime.settls":
		// The bootstrap uses the assembly ABI0 leaf directly, before TLS
		// is available. An ABI wrapper cannot be used at this point.
		relocs := ldr.Relocs(s)
		return ldr.SymVersion(s) == sym.SymVerABI0 && ldr.IsFromAssembly(s) && relocs.Count() == 0
	// Scalar type dictionaries may retain these leaf equality routines.
	case "runtime.memequal0", "runtime.memequal8", "runtime.memequal16", "runtime.memequal32", "runtime.memequal64", "runtime.memequal128":
		return true
	case *flagEntrySymbol, "runtime.ownershipAlloc", "runtime.ownershipFree", "runtime.ownershipWrite",
		"runtime.ownershipGrowSlice", "runtime.ownershipResize", "runtime.memmove",
		"runtime.ownershipMap", "runtime.ownershipUnmap", "runtime.ownershipFatal":
		return true
	}
	return false
}
