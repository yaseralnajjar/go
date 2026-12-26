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

// Generate accesses to four records. Track mutation by record number,
// independently of the IR path used to reach each element. The last
// record is exported and must never acquire a local publication proof.
func FuzzPublishedValues(f *testing.F) {
	initReleaseTestTypes()
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	pkg := types.NewPkg("ownership.publish", "publish")
	types.LocalPkg = pkg
	pos := src.NoXPos
	word := types.Types[types.TINT]
	pair := types.NewArray(word, 2)
	field := types.NewField(pos, pkg.Lookup("pair"), pair)
	record := types.NewStruct([]*types.Field{field})
	types.CalcSize(record)
	sig := types.NewSignature(nil, nil, nil)
	zero := ir.NewBasicLit(pos, word, constant.MakeInt64(0))
	for _, b := range [][]byte{nil, {0}, {1, 5}, {4, 32, 6}, {18, 25}, {16, 64, 2}, {0xc8, 0x4a, 0xf3}, {0xf, 0xa1, 0x47}} {
		f.Add(b, byte(0))
		f.Add(b, byte(1))
	}
	f.Fuzz(func(t *testing.T, data []byte, address byte) {
		if len(data) > 32 {
			return
		}
		initFn := ir.NewFunc(pos, pos, pkg.Lookup("init.0"), sig)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("work"), sig)
		p := ir.NewPackage(true)
		p.Funcs = []*ir.Func{initFn, fn}
		p.Inits = []*ir.Func{initFn}
		for i, key := range []string{"a", "b", "c", "D"} {
			x := ir.NewNameAt(pos, pkg.Lookup(key), record)
			x.Class = ir.PEXTERN
			x.SetAddrtaken(address&(1<<i) != 0)
			p.Externs = append(p.Externs, x)
		}
		element := func(i byte) ir.Node {
			s := ir.NewSelectorExpr(pos, ir.ODOT, p.Externs[i], field.Sym)
			s.Selection = field
			s.SetType(pair)
			index := ir.NewIndexExpr(pos, s, zero)
			index.SetType(word)
			index.SetTypecheck(1)
			return index
		}
		blocked := address | 8
		for _, b := range data {
			i, j, op := b&3, (b>>2)&3, (b>>4)&7
			x, y := element(i), element(j)
			var stmt ir.Node
			mask := byte(1 << i)
			switch op {
			case 0:
				stmt = ir.NewAssignStmt(pos, ir.NewNameAt(pos, pkg.Lookup("local"), word), x)
				mask = 0
			case 1:
				stmt = ir.NewAssignStmt(pos, x, y)
			case 2:
				stmt = ir.NewAssignOpStmt(pos, ir.OADD, x, y)
			case 3:
				stmt = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, y}, ir.Nodes{y, x})
				mask |= 1 << j
			case 4:
				stmt = ir.NewRangeStmt(pos, x, nil, zero, nil, false)
			case 5:
				stmt = ir.NewRangeStmt(pos, nil, x, y, nil, false)
			case 6:
				stmt = ir.NewAssignStmt(pos, p.Externs[i], p.Externs[j])
			case 7:
				stmt = ir.NewAddrExpr(pos, x)
			}
			if b&128 != 0 && op != 7 {
				initFn.Body = append(initFn.Body, stmt)
			} else {
				blocked |= mask
				fn.Body = append(fn.Body, ir.NewBlockStmt(pos, ir.Nodes{stmt}))
			}
		}
		values := publishedValues(p)
		for i, x := range p.Externs {
			if want := blocked&(1<<i) == 0; values[x] != want {
				t.Fatalf("publication of %v = %t, want %t", x, values[x], want)
			}
		}
	})
}
