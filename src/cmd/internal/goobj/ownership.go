// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package goobj

import (
	"encoding/binary"
	"fmt"
	"internal/abi"

	"cmd/internal/objabi"
)

// OwnershipAssembly matches all the assembly members of a checked package
// to its compiler-generated ABI wrappers. Both the build driver and linker
// check the actual objects before dead code elimination.
type OwnershipAssembly struct {
	pending map[string]bool
	seen    bool
}

// NewOwnershipAssembly reads the declaration list. The compiler permits
// only ABI0 definitions of func() and forbids assembly references, so there
// is exactly one ABIInternal wrapper per declaration, including dead ones.
func NewOwnershipAssembly(r *Reader) (*OwnershipAssembly, error) {
	if r.Flags() != ObjFlagStd|ObjFlagOwnership|ObjFlagUnlinkable|ObjFlagOwnershipAssembly {
		return nil, fmt.Errorf("invalid ownership assembly header")
	}
	a := &OwnershipAssembly{pending: make(map[string]bool)}
	first := r.NSym() + r.NHashed64def() + r.NHasheddef()
	for i := range r.NNonpkgdef() {
		s := r.Sym(uint32(first + i))
		if s.ABIWrapper() {
			name := s.Name(r)
			if objabi.SymKind(s.Type()) != objabi.STEXT || s.ABI() != 1 || name == "" || a.pending[name] {
				return nil, fmt.Errorf("invalid ownership ABI wrapper %q", name)
			}
			a.pending[name] = true
		}
	}
	return a, nil
}

// Add checks one unmodified assembler output. No exported data, hidden
// text, package imports or relocations in executable bytes are permitted.
func (a *OwnershipAssembly) Add(r *Reader, arch string) error {
	if r == nil || r.Flags() != ObjFlagStd|ObjFlagFromAssembly || r.NPkg() != 1 || len(r.Autolib()) != 0 ||
		r.NHashed64def() != 0 || r.NRefFlags() != 0 || r.NRefName() != 0 {
		return fmt.Errorf("unexpected ownership assembly member or references")
	}
	first := uint32(r.NSym() + r.NHasheddef())
	for i := range first {
		s := r.Sym(i)
		kind := objabi.SymKind(s.Type())
		// The assembler emits anonymous function metadata, PC tables
		// and DWARF. Only debug information can have relocations.
		debug := kind == objabi.SDWARFLINES || kind == objabi.SDWARFFCN
		if s.Name(r) != "" || s.Flag() != 0 || s.Flag2() != 0 || r.NAux(i) != 0 ||
			!debug && (r.NReloc(i) != 0 || kind != objabi.SDATA && kind != objabi.SRODATA) {
			return fmt.Errorf("unexpected ownership assembly symbol %q", s.Name(r))
		}
	}
	for j := range r.NNonpkgdef() {
		i := first + uint32(j)
		s := r.Sym(i)
		name := s.Name(r)
		if !a.pending[name] || objabi.SymKind(s.Type()) != objabi.STEXT || s.ABI() != 0 ||
			s.Flag() != SymFlagNoSplit || s.Flag2() != 0 || r.NReloc(i) != 0 ||
			int(s.Siz()) != r.DataSize(i) || !returnsOnly(arch, r.Data(i)) || !frameless(r, i) {
			return fmt.Errorf("ownership: cannot verify assembly function %q as a frameless return", name)
		}
		delete(a.pending, name)
	}
	a.seen = true
	return nil
}

// returnsOnly recognizes RET, optionally preceded by a direct forward
// jump over inert marker bytes to that RET. No other entry or exit exists.
func returnsOnly(arch string, code []byte) bool {
	if arch != "amd64" || len(code) == 0 || code[len(code)-1] != 0xc3 {
		return false
	}
	return len(code) == 1 || len(code) >= 3 && code[0] == 0xeb && int(int8(code[1])) == len(code)-3
}

func frameless(r *Reader, i uint32) bool {
	var found, pcsp bool
	var slot int
	for j := range r.NAux(i) {
		aux := r.Aux(i, j)
		ref := aux.Sym()
		switch aux.Type() {
		case AuxFuncInfo:
			if found || ref.PkgIdx != PkgIdxSelf || ref.SymIdx >= uint32(r.NSym()) || objabi.SymKind(r.Sym(ref.SymIdx).Type()) != objabi.SDATA {
				return false
			}
			var info FuncInfo
			b := r.Data(ref.SymIdx)
			if len(b) < 16 || info.ReadLocals(b) != 0 || info.ReadFuncFlag(b) != abi.FuncFlagAsm ||
				info.ReadFuncID(b) != abi.FuncIDNormal || info.ReadOwnershipValueWorker(b) != 0 {
				return false
			}
			if args := int32(info.ReadArgs(b)); args != 0 && args != abi.ArgsSizeUnknown {
				return false
			}
			found = true
		case AuxFuncdata:
			// Accept only the assembler's references to metadata for
			// this declaration. No user-provided pointer maps.
			var suffix string
			switch slot {
			case abi.FUNCDATA_ArgsPointerMaps:
				suffix = ".args_stackmap"
			case abi.FUNCDATA_ArgInfo:
				suffix = ".arginfo0"
			}
			slot++
			if ref == (SymRef{}) {
				continue
			}
			if suffix == "" || ref.PkgIdx != PkgIdxNone || ref.SymIdx < uint32(r.NNonpkgdef()) ||
				ref.SymIdx >= uint32(r.NNonpkgdef()+r.NNonpkgref()) {
				return false
			}
			idx := uint32(r.NSym()+r.NHasheddef()) + ref.SymIdx
			if r.Sym(idx).Name(r) != r.Sym(i).Name(r)+suffix {
				return false
			}
		case AuxPcsp:
			// One PC range spanning the entire leaf, with stack delta
			// zero (the initial value -1 plus zigzag-encoded +1).
			if pcsp || ref.PkgIdx != PkgIdxHashed || ref.SymIdx >= uint32(r.NHasheddef()) {
				return false
			}
			b := r.Data(uint32(r.NSym()) + ref.SymIdx)
			if len(b) < 3 || b[0] != 2 || b[len(b)-1] != 0 {
				return false
			}
			n, size := binary.Uvarint(b[1:])
			if n != uint64(r.DataSize(i)) || size != len(b)-2 {
				return false
			}
			pcsp = true
		case AuxDwarfInfo, AuxDwarfLines, AuxPcfile, AuxPcline, AuxPcinline:
		default:
			return false
		}
	}
	return found && pcsp
}

// Complete rejects missing members even if no live Go code refers to them.
func (a *OwnershipAssembly) Complete() error {
	if !a.seen || len(a.pending) != 0 {
		return fmt.Errorf("ownership: incomplete assembly definitions")
	}
	return nil
}
