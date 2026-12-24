// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// The data identifies a fresh result contract without encoding indices.
// Independently reconstruct the expected slots from source types.
func FuzzTextTupleSummary(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("text.tuple", "tuple")
	choices := []*types.Type{types.Types[types.TSTRING], types.Types[types.TINT], types.Types[types.TBOOL], types.NewPtr(types.Types[types.TINT]), types.NewSlice(types.Types[types.TUINT8])}
	for _, seed := range [][]byte{{0, 1}, {2, 0}, {1, 0, 2}, {1, 1}, {0, 0}, {3, 0}, {0, 4}, {5, 6}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 2 || len(data) > 12 {
			return
		}
		old := typecheck.Target
		typecheck.Target = ir.NewPackage(true)
		defer func() { typecheck.Target = old }()
		var out []*types.Field
		count := 0
		plain := true
		for i, k := range data {
			var sym *types.Sym
			if data[0]&128 != 0 {
				sym = pkg.LookupNum("r", i)
			}
			j := int(k) % len(choices)
			switch j {
			case 0:
				count++
			case 1, 2:
			default:
				plain = false
			}
			out = append(out, types.NewField(pos, sym, choices[j]))
		}
		for _, checked := range []bool{false, true} {
			fields := out
			tag := uint64(freshResult)
			var tail []byte
			if checked {
				fields = append(fields, types.NewField(pos, nil, types.ErrorType))
				tag, tail = textErrorResult, []byte{0}
			}
			fn := ir.NewFunc(pos, pos, pkg.Lookup("Read"), types.NewSignature(nil, nil, fields))
			err := ReadSummary(strings.NewReader(trailer(0, tag, tail)), fn)
			want := count > 0 && plain
			if (err == nil) != want {
				t.Fatalf("fields %v checked %t: error %v, want valid %t", data, checked, err, want)
			}
			if checked {
				static := types.NewField(pos, nil, types.Types[types.TSTRING])
				fn.Nname.SetType(types.NewSignature(nil, nil, append(out, static, static)))
			}
			got := ownedText(fn)
			for i := range fn.Type().Results() {
				owns := want && i < len(data) && int(data[i])%len(choices) == 0
				if got.owns(i) != owns {
					t.Fatalf("fields %v checked %t: slot %d, want owned %t", data, checked, i, owns)
				}
			}
		}
	})
}

func TestTextErrorEffects(t *testing.T) {
	for i := range 256 {
		flags := byte(i)
		data := trailer(1, textErrorResult, []byte{flags, 0})
		fact, err := readSummary(strings.NewReader(data), 1)
		want := flags & ^(errorElements|errorSchedules) == 0
		if (err == nil) != want || (fact != nil) != want || want && (!fact.ErrorResult || fact.Result != freshResult || errorEffects(*fact) != flags) {
			t.Fatalf("flags %#02x: %+v, %v, want valid %v", flags, fact, err, want)
		}
	}
}

// Check that the reader cannot mistake a status field or a different
// storage type for a borrow, regardless of its position in the result.
func FuzzSplitViewSummary(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("text.split", "split")
	str := types.Types[types.TSTRING]
	choices := []*types.Type{str, types.Types[types.TBOOL], types.Types[types.TINT], types.NewPtr(str), types.NewSlice(str), types.ErrorType}
	for _, seed := range [][]byte{{0, 0}, {0, 1}, {0, 0, 1}, {0, 0, 0, 0}, {0, 1, 0}, {0, 3}, {0, 5}} {
		f.Add(seed, byte(0), byte(0))
	}
	f.Fuzz(func(t *testing.T, data []byte, source, mask byte) {
		if len(data) < 2 || len(data) > 24 {
			return
		}
		old := typecheck.Target
		typecheck.Target = ir.NewPackage(true)
		defer func() { typecheck.Target = old }()
		in := []*types.Field{types.NewField(pos, pkg.Lookup("s"), str)}
		var out []*types.Field
		want := source == 0 && mask == 0
		for i, b := range data {
			k := int(b) % len(choices)
			if k != 0 && !(i == len(data)-1 && k == 1) {
				want = false
			}
			var name *types.Sym
			if data[0]&128 != 0 {
				name = pkg.LookupNum("result", i)
			}
			out = append(out, types.NewField(pos, name, choices[k]))
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("Split"), types.NewSignature(nil, in, out))
		err := ReadSummary(strings.NewReader(trailer(1, stringViewResult, []byte{source, mask})), fn)
		fact, ok := typecheck.Target.OwnershipSummaries[fn]
		if (err == nil) != want || ok != want || ok && (fact.Result != stringViewResult || fact.View.Source != 0 || fact.ErrorResult) {
			t.Fatalf("fields %v source %d mask %d: %+v, %v, want valid %v", data, source, mask, fact, err, want)
		}
	})
}
