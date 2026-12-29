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

// Generate expression trees from a stream of operations. Both launch
// parameters and inline list payloads must abandon the transformation
// if even one leaf is observable or one operation can fail.
func FuzzLocalWord(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.word", "word")
	word := types.Types[types.TINT]
	fn := ir.NewFunc(pos, pos, pkg.Lookup("work"), types.NewSignature(nil, nil, nil))
	variable := func(class ir.Class) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup("value"), word)
		x.Class = class
		x.Curfn = fn
		return x
	}
	local, param := variable(ir.PAUTO), variable(ir.PPARAM)
	alias, global := variable(ir.PAUTO), variable(ir.PEXTERN)
	alias.SetAddrtaken(true)
	for i := range 16 {
		f.Add([]byte{0, 1, byte(i), 2, 3})
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var value ir.Node = local
		want := true
		for _, b := range data[:min(len(data), 48)] {
			var operand ir.Node = ir.NewInt(pos, int64(b))
			op := ir.OADD
			switch b & 15 {
			case 0, 1:
				operand = param
			case 2:
				op = ir.OSUB
			case 3:
				op = ir.OMUL
			case 4:
				op = ir.OAND
			case 5:
				op = ir.OOR
			case 6:
				op = ir.OXOR
			case 7:
				operand = local
			case 8:
				operand = alias
				want = false
			case 9:
				operand = global
				want = false
			case 10:
				op = ir.ODIV
				want = false
			case 11:
				op = ir.OMOD
				want = false
			case 12, 13:
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
				call.SetType(word)
				operand = call
				want = false
			case 14, 15:
				op = ir.OLSH
				want = false
			}
			left, right := value, operand
			if b&16 != 0 {
				left, right = right, left
			}
			next := ir.NewBinaryExpr(pos, op, left, right)
			next.SetType(word)
			if b&32 != 0 {
				next.SetInit(ir.Nodes{ir.NewAssignStmt(pos, local, param)})
				want = false
			}
			value = next
		}
		if got := localWord(value); got != want {
			t.Fatalf("localWord = %t, want %t for %x", got, want, data)
		}
	})
}
