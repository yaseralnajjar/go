// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A receiver is usable until the next access to its source. Each input
// describes a sequence of straight-line, two-arm or repeating blocks.
// The oracle tracks a single bit. A second iteration is enough to expose
// a conflict between the end of a loop and the beginning of the next trip.
func FuzzBufferLoans(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("buffer.loans", "loans")
	buf := types.NewSlice(types.Types[types.TUINT8])
	field := types.NewField(pos, pkg.Lookup("b"), buf)
	record := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("record")))
	record.SetUnderlying(types.NewStruct([]*types.Field{field}))
	types.CalcSize(record)
	for _, seed := range [][]byte{{}, {1, 2}, {2, 1}, {9, 1}, {25, 1}, {41, 1}, {5}, {6}, {10}, {11}, {45}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		data = data[:min(len(data), 32)]
		fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), types.NewSignature(nil, nil, nil))
		backing := ir.NewNameAt(pos, pkg.Lookup("b"), buf)
		backing.Class, backing.Curfn = ir.PPARAM, fn
		r := ir.NewNameAt(pos, pkg.Lookup("r"), record.PtrTo())
		r.Class, r.Curfn = ir.PAUTO, fn
		k := ir.NewStructKeyExpr(pos, field, backing)
		lit := ir.NewCompLitExpr(pos, ir.OSTRUCTLIT, record, ir.Nodes{k})
		lit.SetTypecheck(1)
		ptr := ir.NewAddrExpr(pos, lit)
		ptr.SetType(r.Type())
		as := ir.NewAssignStmt(pos, r, ptr)
		as.Def, r.Defn = true, as
		fn.Body = ir.Nodes{as}
		var loans bufferLoans
		if !loans.bind(r, nil) {
			t.Fatal("missing loan")
		}
		op := func(read bool) ir.Node {
			if read {
				return ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{r})
			}
			return ir.NewUnaryExpr(pos, ir.OCLEAR, backing)
		}
		valid, live := true, true
		step := func(read bool) {
			if read {
				valid = valid && live
			} else {
				live = false
			}
		}
		for _, b := range data {
			x, y := b&1 != 0, b&2 != 0
			switch (b >> 2) % 3 {
			case 0:
				fn.Body = append(fn.Body, op(x))
				step(x)
			case 1:
				fn.Body = append(fn.Body, ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{op(x)}, ir.Nodes{op(y)}))
				before := live
				step(x)
				left := live
				live = before
				step(y)
				live = live && left
			case 2:
				fn.Body = append(fn.Body, ir.NewForStmt(pos, nil, ir.NewBool(pos, true), nil, ir.Nodes{op(x), op(y)}, false))
				for range 2 {
					step(x)
					step(y)
				}
			}
		}
		for _, lowered := range []bool{false, true} {
			if got := loans.check(fn, lowered); got != valid {
				t.Fatalf("program=%x lowered=%t accepted=%t want=%t", data, lowered, got, valid)
			}
		}
		k.Value = ir.NewNameAt(pos, pkg.Lookup("other"), buf)
		if loans.check(fn, true) {
			t.Fatal("accepted substituted backing array")
		}
	})
}
