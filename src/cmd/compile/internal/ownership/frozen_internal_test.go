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
	f.Add([]byte{})
	f.Add([]byte{255, 255})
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
		if nonzero != (len(set) > 0 && !values[0]) || (val != nil) != (nonzero && len(values) == 1) {
			t.Fatalf("values %v: got %v, %v", values, val, nonzero)
		}
		if val != nil {
			if x, ok := constant.Int64Val(val); !ok || !values[x] {
				t.Fatalf("values %v: inferred %v", values, val)
			}
		}
	})
}

// Check a masked table lookup against the set of possible decoded
// widths. No qualifying tag means no lower bound.
func FuzzTableWidth(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{0xf0, 0xf1, 2, 0x13, 0x34}, byte(7), byte(0), byte(239))
	f.Add([]byte{0, 1, 2, 3}, byte(1), byte(1), byte(3))
	f.Add([]byte{255}, byte(255), byte(255), byte(255))
	f.Add([]byte{}, byte(0), byte(0), byte(0))
	f.Fuzz(func(t *testing.T, table []byte, mask, lo, hi byte) {
		if len(table) > 256 {
			return
		}
		var widths [256]bool
		rows := make(ir.Nodes, len(table))
		for i, v := range table {
			rows[i] = ir.NewInt(src.NoXPos, int64(v))
			if v >= lo && v <= hi {
				widths[v&mask] = true
			}
		}
		want := int64(0)
		for i, seen := range widths {
			if seen {
				want = int64(i)
				break
			}
		}
		got := maskedWidth(rows, int64(mask), int64(lo), int64(hi))
		if got != want {
			t.Fatalf("mask %#x interval [%d,%d] table %x: got %d, want %d", mask, lo, hi, table, got, want)
		}
	})
}

func TestFrozenLookupGuard(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("lookup.proof", "proof")
	ptr := types.NewPtr(types.Types[types.TINT])
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, ptr)})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("find"), sig)
	other := ir.NewFunc(pos, pos, pkg.Lookup("other"), sig)
	for _, name := range []string{"valid", "detached", "moved", "renamed", "different definition", "retargeted", "deferred", "inverted", "other row", "extra init", "missing init", "absent use", "unguarded"} {
		t.Run(name, func(t *testing.T) {
			p := ir.NewNameAt(pos, pkg.Lookup("row"), ptr)
			q := ir.NewNameAt(pos, pkg.Lookup("otherRow"), ptr)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
			as := ir.NewAssignStmt(pos, p, call)
			p.Defn = as
			as.Def = true
			cond := ir.NewBinaryExpr(pos, ir.ONE, p, ir.NewNilExpr(pos, ptr))
			stmt := ir.NewIfStmt(pos, cond, nil, nil)
			stmt.SetInit(ir.Nodes{as})
			g := lookupGuard{stmt: stmt, row: p, target: fn}
			switch name {
			case "detached":
				as = ir.NewAssignStmt(pos, p, call)
			case "moved":
				stmt = ir.NewIfStmt(pos, cond, nil, nil)
			case "renamed":
				as.X = q
			case "different definition":
				p.Defn = nil
			case "retargeted":
				call.Fun = other.Nname
			case "deferred":
				call.GoDefer = true
			case "inverted":
				cond.SetOp(ir.OEQ)
			case "other row":
				cond.X = q
			case "extra init":
				cond.SetInit(ir.Nodes{ir.NewAssignStmt(pos, p, q)})
			case "missing init":
				stmt.SetInit(nil)
			case "absent use":
				stmt.Else = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{p})}
			case "unguarded":
				g = lookupGuard{}
			}
			if got := g.valid(call, as, stmt); got != (name == "valid") {
				t.Fatalf("accepted=%v", got)
			}
		})
	}
}
