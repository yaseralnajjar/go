// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/internal/objabi"
	"cmd/link/internal/loader"
	"cmd/link/internal/sym"
	"internal/buildcfg"
	"strings"
)

// Verify the native ABI0 CPUID and XGETBV leaves, including the precise
// stack slots read and written. The build level embeds a single immediate.
func ownershipCPULeaf(name string, code []byte, level int) bool {
	switch name {
	case "internal/cpu.cpuid":
		return string(code) == "\x8b\x44\x24\x08\x8b\x4c\x24\x0c\x0f\xa2"+
			"\x89\x44\x24\x10\x89\x5c\x24\x14\x89\x4c\x24\x18\x89\x54\x24\x1c\xc3"
	case "internal/cpu.xgetbv":
		return string(code) == "\xb9\x00\x00\x00\x00\x0f\x01\xd0\x89\x44\x24\x08\x89\x54\x24\x0c\xc3"
	case "internal/cpu.getGOAMD64level":
		return len(code) == 9 && string(code[:4]) == "\xc7\x44\x24\x08" &&
			int(code[4]) == level && string(code[5:]) == "\x00\x00\x00\xc3"
	}
	return false
}

func ownershipCPUText(ldr *loader.Loader, s loader.Sym) bool {
	name := ldr.SymName(s)
	if !ldr.IsFromAssembly(s) {
		return ldr.SymVersion(s) == sym.SymVerABIInternal &&
			(name == "internal/cpu.OwnershipDetect" || name == "internal/cpu.OwnershipDerive")
	}
	rs := ldr.Relocs(s)
	return ldr.SymVersion(s) == sym.SymVerABI0 && rs.Count() == 0 &&
		ownershipCPULeaf(name, ldr.Data(s), buildcfg.GOAMD64)
}

// Read-only references are proven by the compiler before and after
// lowering. Require direct references to the same data as the runtime,
// with no relocation through a saved address or mutable binding.
func ownershipCPURead(ldr *loader.Loader, r loader.Reloc) bool {
	x := r.Sym()
	if x == 0 || r.Type() != objabi.R_PCREL || r.Siz() != 4 || r.Weak() ||
		r.Add() < 0 || r.Add() >= ldr.SymSize(x) {
		return false
	}
	name, ok := strings.CutPrefix(ldr.SymName(x), "internal/cpu.")
	return ok && (name == "CacheLineSize" || objabi.OwnershipCPURecord(name))
}
