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
