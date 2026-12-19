// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestRowLookupSummary(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("lookup.archive", "leaf")
	str := types.Types[types.TSTRING]
	word := types.Types[types.TINT]
	row := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Row")))
	row.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, pkg.Lookup("Text"), str)}))
	types.CalcSize(row)
	ptr := types.NewPtr(row)
	for _, tt := range []struct {
		name     string
		arg, out *types.Type
		tag      uint64
		bits     byte
		valid    bool
	}{
		{"string", str, ptr, rowResult, 1, true},
		{"index", word, ptr, rowResult, 0, true},
		{"fresh", str, ptr, freshResult, 1, false},
		{"copy", str, row, rowResult, 1, false},
		{"other pointer", str, types.NewPtr(word), rowResult, 1, false},
		{"owner key", types.NewPtr(word), ptr, rowResult, 0, false},
		{"scalar borrow", word, ptr, rowResult, 1, false},
		{"field borrow", str, ptr, firstParamResult, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			typecheck.Target = &ir.Package{}
			key := types.NewField(pos, pkg.Lookup("key"), tt.arg)
			result := types.NewField(pos, nil, tt.out)
			sig := types.NewSignature(nil, []*types.Field{key}, []*types.Field{result})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("Find"), sig)
			wire := trailer(1, tt.tag, []byte{tt.bits})
			err := ReadSummary(strings.NewReader(wire), fn)
			if (err == nil) != tt.valid || rowLookup(fn) != tt.valid {
				t.Fatalf("accepted=%t, error=%v", rowLookup(fn), err)
			}
			if tt.valid {
				var out bytes.Buffer
				WriteSummary(&out, fn)
				if out.String() != wire {
					t.Fatalf("lookup changed from %x to %x", wire, out.Bytes())
				}
			}
		})
	}
}
