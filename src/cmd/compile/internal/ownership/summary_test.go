// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func trailer(arity int, mask []byte) string {
	data := append([]byte(summaryMagic), summaryVersion)
	data = binary.AppendUvarint(data, uint64(arity))
	return string(append(data, mask...))
}

// Helpers appended during lowering have no entry in the write-effect graph.
// Absence of a write is evidence for a checked body only.
func TestSummaryCheckedBodies(t *testing.T) {
	frame := types.NewPtr(types.NewStruct(nil))
	makeFunc := func(name string) *ir.Func {
		param := types.NewField(src.NoXPos, &types.Sym{Name: "frame", Pkg: types.LocalPkg}, frame)
		fn := ir.NewFunc(src.NoXPos, src.NoXPos, &types.Sym{Name: name, Pkg: types.LocalPkg}, types.NewSignature(nil, []*types.Field{param}, nil))
		fn.DeclareParams(true)
		fn.Body = ir.Nodes{ir.NewReturnStmt(src.NoXPos, nil)}
		return fn
	}
	reader, writer, drain := makeFunc("read"), makeFunc("write"), makeFunc(".ownershipDefer2")
	checked := []*ir.Func{reader, writer}
	pkg := &ir.Package{Funcs: append(checked, drain)}
	recordReadOnly(pkg, checked, map[*ir.Name]bool{writer.Dcl[0]: true})
	if len(pkg.OwnershipReadOnly) != 1 || !readsParam(pkg.OwnershipReadOnly[reader], 0) {
		t.Fatalf("want a read-only summary for the checked reader alone")
	}
}

func TestSummary(t *testing.T) {
	for _, arity := range []int{1, 7, 8, 9, 16, 17, 127, 128, 129} {
		mask := make([]byte, (arity+7)/8)
		mask[0] = 1
		mask[(arity-1)/8] |= 1 << ((arity - 1) % 8)
		wire := trailer(arity, mask)
		bits, err := readSummary(strings.NewReader(wire), arity)
		if err != nil || !bytes.Equal(bits, mask) || !readsParam(bits, 0) || !readsParam(bits, arity-1) || readsParam(bits, arity) {
			t.Errorf("arity %d: got %x, %v", arity, bits, err)
		}
		for i := range len(wire) {
			got, err := readSummary(strings.NewReader(wire[:i]), arity)
			if got != nil || i >= len(summaryMagic) && err == nil {
				t.Errorf("arity %d truncated to %d: got %x, %v", arity, i, got, err)
			}
		}
	}
	for _, wire := range []string{
		trailer(0, nil), trailer(1, nil), trailer(1, []byte{0}),
		trailer(2, []byte{1}), trailer(1, []byte{2}), trailer(1, []byte{1, 0}),
		summaryMagic + "\x01\x81\x00\x01", summaryMagic + "\x01" + strings.Repeat("\xff", 10),
	} {
		if got, err := readSummary(strings.NewReader(wire), 1); got != nil || err == nil {
			t.Errorf("invalid %x: got %x, %v", wire, got, err)
		}
	}
	for _, wire := range []string{"", "other", summaryMagic + "\x02\x01\xff"} {
		if got, err := readSummary(strings.NewReader(wire), 1); got != nil || err != nil {
			t.Errorf("unknown %x: got %x, %v", wire, got, err)
		}
	}
}

func FuzzReadSummary(f *testing.F) {
	f.Add(uint16(1), trailer(1, []byte{1}))
	f.Add(uint16(8), trailer(8, []byte{0xff}))
	f.Add(uint16(9), trailer(9, []byte{0, 1}))
	f.Add(uint16(0), summaryMagic)
	f.Fuzz(func(t *testing.T, count uint16, data string) {
		bits, err := readSummary(strings.NewReader(data), int(count))
		if bits != nil && (err != nil || len(bits) != (int(count)+7)/8 || trailer(int(count), bits) != data) {
			t.Fatalf("noncanonical result for %d formals: %x, %v", count, bits, err)
		}
	})
}
