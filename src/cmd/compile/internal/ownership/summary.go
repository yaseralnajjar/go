// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"encoding/binary"
	"errors"
	"io"
	"strings"
)

// A V1 bit certifies that this formal borrows pointer-free storage for the
// duration of a direct call. The function neither writes through the borrow
// nor retains or returns it. Ownership checking enforces the latter two
// properties for every accepted borrow. The write proof is per formal.
const summaryMagic = "GoOB"
const summaryVersion = 1

func readsParam(bits []byte, i int) bool {
	return i/8 < len(bits) && bits[i/8]&(1<<uint(i%8)) != 0
}

func borrowFormal(f *types.Field) bool {
	return f.Sym != nil && !f.Sym.IsBlank() && (pointer(f.Type) || view(f.Type))
}

func concreteBody(fn *ir.Func) bool {
	return fn.Sym().Pkg == types.LocalPkg && fn.OClosure == nil && !fn.Dupok() && !fn.Wrapper() &&
		!fn.Type().HasShape() && fn.Type().Recv() == nil && len(fn.Body) != 0
}

func recordReadOnly(pkg *ir.Package, checked []*ir.Func, writes map[*ir.Name]bool) {
	for _, fn := range checked {
		if _, aliases := pkg.OwnershipResultParam[fn]; aliases || !concreteBody(fn) {
			continue
		}
		var bits []byte
		for i, f := range fn.Type().Params() {
			p, ok := f.Nname.(*ir.Name)
			if !borrowFormal(f) || !ok || p == nil || p.Curfn != fn || p.Class != ir.PPARAM || writes[p] {
				continue
			}
			if bits == nil {
				bits = make([]byte, (fn.Type().NumParams()+7)/8)
			}
			bits[i/8] |= 1 << uint(i%8)
		}
		saveSummary(pkg, fn, bits)
	}
}

func saveSummary(pkg *ir.Package, fn *ir.Func, bits []byte) {
	if len(bits) == 0 {
		return
	}
	if pkg.OwnershipReadOnly == nil {
		pkg.OwnershipReadOnly = make(map[*ir.Func][]byte)
	}
	pkg.OwnershipReadOnly[fn] = bits
}

// WriteSummary appends to a length-delimited, standalone ObjFunc extension
// after its SyncEOF. Ordinary readers finish at that marker. Imported
// extensions are copied intact by the export linker.
func WriteSummary(w *bytes.Buffer, fn *ir.Func) {
	bits := typecheck.Target.OwnershipReadOnly[fn]
	if len(bits) == 0 {
		return
	}
	w.WriteString(summaryMagic)
	w.WriteByte(summaryVersion)
	var count [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(count[:], uint64(fn.Type().NumParams()))
	w.Write(count[:n])
	w.Write(bits)
}

// ReadSummary installs a recognised proof only after validating the whole
// trailer. Missing and unknown formats leave imported formals exclusive.
func ReadSummary(r *strings.Reader, fn *ir.Func) error {
	bits, err := readSummary(r, fn.Type().NumParams())
	if err != nil || bits == nil {
		return err
	}
	for i, f := range fn.Type().Params() {
		if readsParam(bits, i) && !borrowFormal(f) {
			return errors.New("ineligible formal")
		}
	}
	saveSummary(typecheck.Target, fn, bits)
	return nil
}

func readSummary(r *strings.Reader, arity int) ([]byte, error) {
	var magic [len(summaryMagic)]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil || string(magic[:]) != summaryMagic {
		return nil, nil
	}
	version, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	if version != summaryVersion {
		return nil, nil
	}
	before := r.Len()
	count, err := binary.ReadUvarint(r)
	if err != nil || count != uint64(arity) {
		return nil, errors.New("invalid formal count")
	}
	var canonical [binary.MaxVarintLen64]byte
	if binary.PutUvarint(canonical[:], count) != before-r.Len() {
		return nil, errors.New("noncanonical formal count")
	}
	n := arity / 8
	if arity%8 != 0 {
		n++
	}
	if n == 0 || r.Len() != n {
		return nil, errors.New("invalid bitmap length")
	}
	bits := make([]byte, n)
	if _, err := io.ReadFull(r, bits); err != nil {
		return nil, err
	}
	if bytes.Count(bits, []byte{0}) == len(bits) || arity%8 != 0 && bits[n-1]>>uint(arity%8) != 0 {
		return nil, errors.New("invalid bitmap")
	}
	return bits, nil
}
