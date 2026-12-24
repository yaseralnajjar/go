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

// The data identifies a fresh allocation but does not encode its index.
// Independently reconstruct the expected unique slot from source types.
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
		index, count := -1, 0
		plain := true
		for i, k := range data {
			var sym *types.Sym
			if data[0]&128 != 0 {
				sym = pkg.LookupNum("r", i)
			}
			j := int(k) % len(choices)
			switch j {
			case 0:
				index = i
				count++
			case 1, 2:
			default:
				plain = false
			}
			out = append(out, types.NewField(pos, sym, choices[j]))
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("Read"), types.NewSignature(nil, nil, out))
		err := ReadSummary(strings.NewReader(trailer(0, freshResult, nil)), fn)
		want := count == 1 && plain
		if got := ownedTextIndex(fn); (err == nil) != want || (got >= 0) != want || want && got != index {
			t.Fatalf("fields %v: slot %d, error %v, want valid %t at %d", data, got, err, want, index)
		}
	})
}
