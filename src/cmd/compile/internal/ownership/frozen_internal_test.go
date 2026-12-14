// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Build several possible input slices and compare column proofs to a
// separate set of actual values. An absent field or a hole contributes
// zero. An empty table has no elements to contribute.
func FuzzFrozenColumns(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("column.test", "column")
	field := types.NewField(pos, pkg.Lookup("step"), types.Types[types.TINT])
	other := types.NewField(pos, pkg.Lookup("data"), types.Types[types.TINT])
	row := types.NewStruct([]*types.Field{field, other})
	rows := types.NewSlice(row)
	f.Add([]byte{3, 3, 255, 3})
	f.Add([]byte{2, 255, 4, 2})
	f.Add([]byte{1, 254, 255, 1})
	f.Add([]byte{253, 255, 7})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 256 {
			return
		}
		var set frozenSet
		values := make(map[int64]bool)
		var lit *ir.CompLitExpr
		for _, v := range b {
			if v == 255 {
				set = append(set, nil)
				lit = nil
				continue
			}
			if lit == nil {
				lit = ir.NewCompLitExpr(pos, ir.OSLICELIT, rows, nil)
				set = append(set, lit)
			}
			lit.Len++
			if v == 254 {
				values[0] = true
				continue
			}
			fields := ir.Nodes{ir.NewStructKeyExpr(pos, other, ir.NewInt(pos, 1))}
			if v == 253 {
				values[0] = true
			} else {
				x := int64(int8(v))
				values[x] = true
				fields = append(fields, ir.NewStructKeyExpr(pos, field, ir.NewInt(pos, x)))
			}
			lit.List = append(lit.List, ir.NewCompLitExpr(pos, ir.OSTRUCTLIT, row, fields))
		}
		val, nonzero := set.columnFacts(field)
		if nonzero != (len(values) > 0 && !values[0]) || (val != nil) != (nonzero && len(values) == 1) {
			t.Fatalf("values %v: got %v, %v", values, val, nonzero)
		}
		if val != nil {
			if x, ok := constant.Int64Val(val); !ok || !values[x] {
				t.Fatalf("values %v: inferred %v", values, val)
			}
		}
	})
}
