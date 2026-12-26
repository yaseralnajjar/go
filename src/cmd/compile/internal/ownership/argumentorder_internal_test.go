// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Compare the planned argument slots with the evaluation points in
// walk.order. The expected sequence is built directly from each opcode,
// independently of the walk over the generated expression trees.
func FuzzArgumentOrder(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("argument.order", "order")
	word := types.Types[types.TINT]
	list := types.NewSlice(word)
	a := ir.NewNameAt(pos, pkg.Lookup("a"), list)
	i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
	result := types.NewField(pos, nil, word)
	next := ir.NewFunc(pos, pos, pkg.Lookup("next"), types.NewSignature(nil, nil, []*types.Field{result}))
	step := func() ir.Node {
		c := ir.NewCallExpr(pos, ir.OCALLFUNC, next.Nname, nil)
		c.SetType(word)
		return c
	}
	const (
		scalarArg = iota
		callArg
		division
		length
		computed
		three
		changed
		quotient
		barrier
		kinds
	)
	f.Add([]byte{quotient, callArg})
	f.Add([]byte{division, callArg})
	f.Add([]byte{length, callArg})
	f.Add([]byte{three, computed, division})
	f.Add([]byte{changed, callArg, barrier})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 32 {
			return
		}
		args := make(ir.Nodes, len(data))
		var early, late []*ir.Node
		var effect, view, blocked bool
		for j, b := range data {
			slot := &args[j]
			switch b % kinds {
			case scalarArg:
				*slot = i
			case callArg:
				*slot = step()
				early = append(early, slot)
				effect = true
			case division:
				d := ir.NewBinaryExpr(pos, ir.ODIV, ir.NewInt(pos, 42), i)
				d.SetType(word)
				*slot = d
				late = append(late, slot)
			case barrier:
				c := step().(*ir.CallExpr)
				c.SetInit(ir.Nodes{ir.NewAssignStmt(pos, i, ir.NewInt(pos, 1))})
				*slot = c
				blocked = true
			default:
				view = true
				s := ir.NewSliceExpr(pos, ir.OSLICE, a, nil, i, nil)
				switch b % kinds {
				case computed:
					s.High = step()
					early = append(early, &s.High)
					effect = true
				case three:
					s = ir.NewSliceExpr(pos, ir.OSLICE3, a, step(), step(), step())
					early = append(early, &s.Low, &s.High, &s.Max)
					effect = true
				case quotient:
					d := ir.NewBinaryExpr(pos, ir.ODIV, ir.NewInt(pos, 42), i)
					d.SetType(word)
					s.High = d
					early = append(early, &s.High)
					effect = true
				case changed:
					sum := ir.NewBinaryExpr(pos, ir.OADD, i, ir.NewInt(pos, 1))
					sum.SetType(word)
					s.High = sum
					early = append(early, &s.High)
				}
				s.SetType(list)
				n := ir.NewUnaryExpr(pos, ir.OLEN, s)
				n.SetType(word)
				*slot = n
				early = append(early, &n.X)
			}
		}
		stmt := ir.NewCallExpr(pos, ir.OPRINTLN, nil, args)
		var want []*ir.Node
		if !blocked && effect && (view || len(late) != 0) {
			want = append(early, late...)
		}
		if got := orderedArguments(stmt); !slices.Equal(got, want) {
			t.Fatalf("arguments %v: got slots %p, want %p", data, got, want)
		}
	})
}
