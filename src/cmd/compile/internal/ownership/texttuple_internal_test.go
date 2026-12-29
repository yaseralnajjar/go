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

// A text result followed by error is either independent or a projection.
// Check the complete flag space with both a valid source and a truncated
// trailer. The error pair has no source position of its own.
func TestTextViewEffects(t *testing.T) {
	for i := range 256 {
		flags := byte(i)
		for _, source := range []byte{0, 1, 2, 127, 128, 255} {
			data := trailer(2, textErrorResult, []byte{flags, source, 0})
			fact, err := readSummary(strings.NewReader(data), 2)
			want := flags & ^errorSchedules == errorView && source < 2
			if (err == nil) != want || (fact != nil) != want || want && (!fact.ErrorResult || fact.Result != stringViewResult || fact.View.Source != int(source) || fact.View.Dynamic || errorEffects(*fact) != flags) {
				t.Fatalf("flags %#02x source %d: %+v, %v, want valid %v", flags, source, fact, err, want)
			}
		}
	}
}

// Derive valid result positions independently of the archive reader.
// Neither the lowered status strings nor a pointer may count as text.
func FuzzErrorStringView(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("text.status", "status")
	str, integer := types.Types[types.TSTRING], types.Types[types.TINT]
	in := []*types.Field{types.NewField(pos, pkg.Lookup("n"), integer), types.NewField(pos, pkg.Lookup("s"), str)}
	kinds := []*types.Type{str, integer, types.Types[types.TBOOL], types.NewPtr(str), types.ErrorType}
	for _, fields := range [][]byte{{0}, {1, 0, 2}, {0, 2, 0}, {2}, {0, 3}, {0, 4}} {
		f.Add(fields, byte(1), byte(0))
	}
	f.Fuzz(func(t *testing.T, data []byte, source, mask byte) {
		if len(data) > 16 {
			return
		}
		old := typecheck.Target
		typecheck.Target = ir.NewPackage(true)
		defer func() { typecheck.Target = old }()
		var out []*types.Field
		valid, hasString := source == 1 && mask == 0, false
		for _, b := range data {
			k := int(b) % len(kinds)
			hasString = hasString || k == 0
			valid = valid && k <= 2
			out = append(out, types.NewField(pos, nil, kinds[k]))
		}
		out = append(out, types.NewField(pos, nil, types.ErrorType))
		fn := ir.NewFunc(pos, pos, pkg.Lookup("Decode"), types.NewSignature(nil, in, out))
		wire := trailer(2, textErrorResult, []byte{errorView, source, mask})
		err := ReadSummary(strings.NewReader(wire), fn)
		if (err == nil) != (valid && hasString) {
			t.Fatalf("results %v, source %d mask %d: %v, want valid %v", data, source, mask, err, valid && hasString)
		}
	})
}
