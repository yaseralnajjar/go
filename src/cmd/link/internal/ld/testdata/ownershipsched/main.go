// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command ownershipsched describes named text symbols in a Go amd64 object
// archive. It inventories inputs to the ownership linker's scheduler design.
// A report is evidence about one build and grants no link permission.
package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"cmd/internal/archive"
	"cmd/internal/goobj"
	"cmd/internal/objabi"
	"golang.org/x/arch/x86/x86asm"
)

type function struct {
	Index        uint32
	Member       string
	ObjectHeader string
	Inlined      []inlined
	Name         string
	ABI          uint16
	TextSHA256   string
	Locals       uint32
	NoSplit      bool
	Relocations  []reloc
	Indirect     []transfer
}

type inlined struct {
	Package  string `json:",omitempty"`
	Parent   int32
	ParentPC int32
	Callee   string
	Ref      goobj.SymRef
}

type reloc struct {
	Offset      int32
	Size        uint8
	Type        string
	Addend      int64
	Target      string
	Ref         goobj.SymRef
	Instruction *transfer `json:",omitempty"`
}

type transfer struct {
	Offset      int
	Instruction string
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: ownershipsched runtime.a symbol ...")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(path string, names []string, out io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	a, err := archive.Parse(f, false)
	if err != nil {
		return err
	}
	found := make(map[string]bool, len(names))
	for _, name := range names {
		found[name] = false
	}
	var result []function
	for _, entry := range a.Entries {
		if entry.Type == archive.EntryNativeObj {
			return fmt.Errorf("%s: native object cannot be inventoried as Go text", entry.Name)
		}
		if entry.Type != archive.EntryGoObj {
			continue
		}
		if entry.Obj.Arch != "amd64" {
			return fmt.Errorf("%s: unsupported architecture %s", entry.Name, entry.Obj.Arch)
		}
		b := make([]byte, entry.Obj.Size)
		if _, err := f.ReadAt(b, entry.Obj.Offset); err != nil {
			return err
		}
		r := goobj.NewReaderFromBytes(b, true)
		if r == nil {
			return fmt.Errorf("%s: invalid Go object", entry.Name)
		}
		var refs map[goobj.SymRef]string
		count := r.NSym() + r.NHashed64def() + r.NHasheddef() + r.NNonpkgdef()
		for i := range uint32(count) {
			s := r.Sym(i)
			name := s.Name(r)
			if _, ok := found[name]; !ok || objabi.SymKind(s.Type()) != objabi.STEXT {
				continue
			}
			if refs == nil {
				refs = make(map[goobj.SymRef]string, r.NRefName())
				for j := range r.NRefName() {
					n := r.RefName(j)
					refs[n.Sym()] = n.Name(r)
				}
			}
			fn, err := describe(r, i, refs)
			if err != nil {
				return fmt.Errorf("%s(%s) %s: %w", path, entry.Name, name, err)
			}
			fn.Member = entry.Name
			fn.ObjectHeader, _, _ = strings.Cut(string(entry.Obj.TextHeader), "\n")
			result = append(result, fn)
			found[name] = true
		}
	}
	for _, name := range names {
		if !found[name] {
			return fmt.Errorf("text symbol %q missing from %s", name, path)
		}
	}
	slices.SortStableFunc(result, func(a, b function) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ABI, b.ABI), cmp.Compare(a.Member, b.Member))
	})
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}

func describe(r *goobj.Reader, i uint32, refs map[goobj.SymRef]string) (function, error) {
	s := r.Sym(i)
	code := r.Data(i)
	fn := function{Index: i, Name: s.Name(r), ABI: s.ABI(), NoSplit: s.NoSplit(), TextSHA256: fmt.Sprintf("%x", sha256.Sum256(code))}
	var haveInfo bool
	for _, a := range r.Auxs(i) {
		if a.Type() == goobj.AuxFuncInfo {
			j, ok := objIndex(r, a.Sym())
			if !ok {
				return fn, fmt.Errorf("nonlocal funcinfo %v", a.Sym())
			}
			var info goobj.FuncInfo
			data := r.Data(j)
			fn.Locals = info.ReadLocals(data)
			lengths := info.ReadFuncInfoLengths(data)
			for k := range lengths.NumInlTree {
				node := info.ReadInlTree(data, lengths.InlTreeOff, k)
				call := inlined{Parent: node.Parent, ParentPC: node.ParentPC, Callee: targetName(r, node.Func, refs), Ref: node.Func}
				if idx := node.Func.PkgIdx; idx > 0 && idx < uint32(r.NPkg()) {
					call.Package = r.Pkg(int(idx))
				}
				fn.Inlined = append(fn.Inlined, call)
			}
			haveInfo = true
		}
	}
	if !haveInfo {
		return fn, fmt.Errorf("missing funcinfo")
	}
	for _, rel := range r.Relocs(i) {
		ref := rel.Sym()
		fn.Relocations = append(fn.Relocations, reloc{
			Offset: rel.Off(), Size: rel.Siz(), Type: objabi.RelocType(rel.Type()).String(),
			Addend: rel.Add(), Target: targetName(r, ref, refs), Ref: ref,
		})
	}
	if err := fn.decode(code); err != nil {
		return fn, err
	}
	return fn, nil
}

func (fn *function) decode(code []byte) error {
	// A zero-width use marker carries no instruction field. Code and
	// R_CALLIND markers are matched below to the containing instruction.
	var positions []int
	for i, r := range fn.Relocations {
		if strings.HasPrefix(r.Type, "RelocType(") {
			return fmt.Errorf("unknown relocation %s", r.Type)
		}
		if r.Size != 0 || r.Type == "R_CALLIND" {
			positions = append(positions, i)
		}
	}
	for offset := 0; offset < len(code); {
		inst, err := x86asm.Decode(code[offset:], 64)
		if err != nil || inst.Op == 0 || inst.Len <= 0 {
			return fmt.Errorf("cannot decode instruction at +%#x", offset)
		}
		switch inst.Op {
		case x86asm.CALL, x86asm.JMP, x86asm.LCALL, x86asm.LJMP:
			if _, direct := inst.Args[0].(x86asm.Rel); !direct {
				fn.Indirect = append(fn.Indirect, transfer{offset, inst.String()})
			}
		}
		end := offset + inst.Len
		for len(positions) > 0 {
			rel := &fn.Relocations[positions[0]]
			start := int(rel.Offset)
			if start >= end {
				break
			}
			if start < offset || start+int(rel.Size) > end {
				return fmt.Errorf("%s at +%#x crosses an instruction boundary", rel.Type, start)
			}
			switch rel.Type {
			case "R_CALL", "R_PCREL":
				if rel.Type == "R_CALL" && inst.Op != x86asm.CALL && inst.Op != x86asm.JMP {
					return fmt.Errorf("call relocation at +%#x on %s", start, inst)
				}
				if inst.PCRel != int(rel.Size) || offset+inst.PCRelOff != start {
					return fmt.Errorf("%s at +%#x does not match the displacement of %s", rel.Type, start, inst)
				}
			case "R_CALLIND":
				if _, direct := inst.Args[0].(x86asm.Rel); inst.Op != x86asm.CALL || direct {
					return fmt.Errorf("indirect call marker at +%#x on %s", start, inst)
				}
			}
			rel.Instruction = &transfer{offset, inst.String()}
			positions = positions[1:]
		}
		offset = end
	}
	if len(positions) > 0 {
		return fmt.Errorf("relocation outside instruction bytes")
	}
	return nil
}

// The Go object format numbers definitions in four consecutive blocks.
func objIndex(r *goobj.Reader, ref goobj.SymRef) (uint32, bool) {
	switch ref.PkgIdx {
	case goobj.PkgIdxSelf:
		return ref.SymIdx, true
	case goobj.PkgIdxHashed64:
		return uint32(r.NSym()) + ref.SymIdx, true
	case goobj.PkgIdxHashed:
		return uint32(r.NSym()+r.NHashed64def()) + ref.SymIdx, true
	case goobj.PkgIdxNone:
		return uint32(r.NSym()+r.NHashed64def()+r.NHasheddef()) + ref.SymIdx, true
	}
	return 0, false
}

func targetName(r *goobj.Reader, ref goobj.SymRef, refs map[goobj.SymRef]string) string {
	if i, ok := objIndex(r, ref); ok {
		return r.Sym(i).Name(r)
	}
	if ref.PkgIdx == goobj.PkgIdxBuiltin {
		name, _ := goobj.BuiltinName(int(ref.SymIdx))
		return name
	}
	return refs[ref]
}
