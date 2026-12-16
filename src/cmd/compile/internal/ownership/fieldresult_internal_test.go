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
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Decode the actual export format against an independent layout model.
// Only byte 0, word 8 and the two half words at 16 and 20 have the
// indicated scalar type. Offsets into padding must never be accepted.
func FuzzFieldResultSummary(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.fieldresult", "leaf")
	u8, u32, u64 := types.Types[types.TUINT8], types.Types[types.TUINT32], types.Types[types.TUINT64]
	pair := types.NewArray(u32, 2)
	row := types.NewStruct([]*types.Field{
		types.NewField(pos, pkg.Lookup("A"), u8),
		types.NewField(pos, pkg.Lookup("B"), u64),
		types.NewField(pos, pkg.Lookup("C"), pair),
	})
	const count = 4096
	matrix := types.NewArray(row, count)
	types.CalcSize(matrix)
	if row.Size() != 24 {
		f.Fatal("unexpected row size")
	}
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	typecheck.Target = new(ir.Package)
	var functions []*ir.Func
	for _, typ := range []*types.Type{u8, u64, u32, pair, row, types.Types[types.TINT64], matrix, types.Types[types.TUINT16]} {
		in := types.NewField(pos, pkg.Lookup("p"), types.NewPtr(matrix))
		out := types.NewField(pos, nil, types.NewPtr(typ))
		sig := types.NewSignature(nil, []*types.Field{in}, []*types.Field{out})
		functions = append(functions, ir.NewFunc(pos, pos, pkg.LookupNum("At", len(functions)), sig))
	}
	for i, off := range []uint64{0, 8, 16, 16, 24, 8, 0, 18, 1, 24 * count, 24*count - 4, ^uint64(0)} {
		f.Add(off, uint8(i%8))
	}
	f.Fuzz(func(t *testing.T, offset uint64, flags uint8) {
		k := flags & 7
		fn := functions[k]
		delete(typecheck.Target.OwnershipSummaries, fn)
		mask := flags >> 3
		data := binary.AppendUvarint(nil, offset)
		wire := trailer(1, fieldResult, append(data, mask))
		residue := offset % 24
		valid := [...]bool{residue == 0, residue == 8, residue == 16 || residue == 20, residue == 16, residue == 0, false, false, false}
		want := mask == 0 && offset < 24*count && valid[k]
		err := ReadSummary(strings.NewReader(wire), fn)
		fact, installed := typecheck.Target.OwnershipSummaries[fn]
		if (err == nil) != want || installed != want {
			t.Fatalf("offset %d kind %d mask %d: installed %v, want %v, error %v", offset, k, mask, installed, want, err)
		}
		if want {
			if fact.Result != fieldResult || fact.FieldOffset != offset {
				t.Fatal("lost location")
			}
			var b bytes.Buffer
			WriteSummary(&b, fn)
			if b.String() != wire {
				t.Fatal("changed export record")
			}
		}
	})
}
