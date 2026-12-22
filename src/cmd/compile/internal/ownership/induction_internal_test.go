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

func TestAdvanceProgress(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("advance.test", "advance")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("scan"), types.NewSignature(nil, nil, nil))
	for _, tc := range []struct {
		name  string
		valid bool
	}{
		{"strict", true}, {"inclusive", true}, {"empty step", false}, {"unguarded", false}, {"short", false}, {"other header", false}, {"overwritten", false}, {"address", false}, {"missing post", false},
		{"tail", true}, {"tail guarded", true}, {"tail unchecked", false}, {"tail overwritten", false}, {"tail continue", false}, {"tail goto", false}, {"post continue", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := ir.NewNameAt(pos, pkg.Lookup("s"), types.Types[types.TSTRING])
			x.Class, x.Curfn = ir.PPARAM, fn
			y := ir.NewNameAt(pos, pkg.Lookup("t"), x.Type())
			y.Class, y.Curfn = ir.PPARAM, fn
			rest := ir.NewSliceExpr(pos, ir.OSLICESTR, x, ir.NewInt(pos, 8), nil, nil)
			rest.SetBounded(true)
			post := ir.NewAssignStmt(pos, x, rest)
			test := ir.NewBinaryExpr(pos, ir.OGE, ir.NewUnaryExpr(pos, ir.OLEN, x), ir.NewInt(pos, 8))
			loop := ir.NewForStmt(pos, nil, test, post, nil, false)
			switch tc.name {
			case "strict":
				loop.Cond = ir.NewBinaryExpr(pos, ir.OGT, test.X, ir.NewInt(pos, 7))
			case "empty step":
				rest.Low = ir.NewInt(pos, 0)
			case "unguarded":
				rest.SetBounded(false)
			case "short":
				test.Y = ir.NewInt(pos, 7)
			case "other header":
				rest.X = y
			case "overwritten":
				loop.Body = ir.Nodes{ir.NewAssignStmt(pos, x, y)}
			case "address":
				x.SetAddrtaken(true)
			case "missing post":
				loop.Post = nil
			case "post continue":
				loop.Body = ir.Nodes{ir.NewBranchStmt(pos, ir.OCONTINUE, nil)}
			case "tail", "tail guarded", "tail unchecked", "tail overwritten", "tail continue", "tail goto":
				loop.Post = nil
				switch tc.name {
				case "tail guarded":
					loop.Body.Append(ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}, nil))
				case "tail unchecked":
					rest.SetBounded(false)
				case "tail overwritten":
					loop.Body.Append(ir.NewAssignStmt(pos, x, y))
				case "tail continue":
					skip := ir.NewBranchStmt(pos, ir.OCONTINUE, pkg.Lookup("outer"))
					loop.Body.Append(ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{skip}, nil))
				case "tail goto":
					loop.Body.Append(ir.NewBranchStmt(pos, ir.OGOTO, pkg.Lookup("again")))
				}
				loop.Body.Append(post)
			}
			if got := boundedTruncation(fn, loop); got != tc.valid {
				t.Fatalf("progress = %t, want %t", got, tc.valid)
			}
		})
	}
}

// Generate nested writes to the traversed header, the index and unrelated
// names. The model uses the target chosen by the generator, independently
// of how that write is represented in the IR.
func FuzzPrivateSliceInduction(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("induction.test", "induction")
	word := types.Types[types.TINT]
	ptrs := types.NewSlice(types.NewPtr(word))
	f.Add(false, byte(0), []byte{})
	f.Add(true, byte(0), []byte{4, 8, 12, 20})
	f.Add(true, byte(0), []byte{1, 9, 14})
	f.Add(false, byte(2), []byte{0, 12})
	f.Fuzz(func(t *testing.T, reverse bool, address byte, writes []byte) {
		if len(writes) > 40 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("scan"), types.NewSignature(nil, nil, nil))
		local := func(sym string, typ *types.Type) *ir.Name {
			n := ir.NewNameAt(pos, pkg.Lookup(sym), typ)
			n.Class, n.Curfn = ir.PAUTO, fn
			return n
		}
		s, x := local("s", ptrs), local("x", ptrs)
		i, j := local("i", word), local("j", word)
		s.SetAddrtaken(address&1 != 0)
		i.SetAddrtaken(address&2 != 0)
		valid := address&3 == 0
		var body ir.Nodes
		for _, w := range writes {
			name := [4]*ir.Name{x, s, i, j}[w%4]
			valid = valid && w%4 != 1 && w%4 != 2
			var write ir.Node
			switch (w >> 2) & 3 {
			case 0:
				write = ir.NewAssignStmt(pos, name, name)
			case 1:
				write = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, name}, ir.Nodes{x, name})
			case 2:
				write = ir.NewRangeStmt(pos, name, nil, ir.NewInt(pos, 3), nil, false)
			case 3:
				as := ir.NewAssignStmt(pos, j, j)
				as.PtrInit().Append(ir.NewAssignStmt(pos, name, name))
				write = as
			}
			if w&16 != 0 {
				write = ir.NewIfStmt(pos, ir.NewBool(pos, true), nil, ir.Nodes{write})
			}
			body = append(body, write)
		}
		length := ir.NewUnaryExpr(pos, ir.OLEN, s)
		var start, test ir.Node
		step := ir.OADD
		if reverse {
			start = ir.NewBinaryExpr(pos, ir.OSUB, length, ir.NewInt(pos, 1))
			test = ir.NewBinaryExpr(pos, ir.OGE, i, ir.NewInt(pos, 0))
			step = ir.OSUB
		} else {
			start = ir.NewInt(pos, 0)
			test = ir.NewBinaryExpr(pos, ir.OLT, i, length)
		}
		as := ir.NewAssignStmt(pos, i, start)
		as.Def, i.Defn = true, as
		post := ir.NewAssignOpStmt(pos, step, i, ir.NewInt(pos, 1))
		loop := ir.NewForStmt(pos, as, test, post, body, false)
		fn.Body = ir.Nodes{loop}
		c := checker{fn: fn}
		c.loopIndices(loop)
		if (len(c.indices) != 0) != valid {
			t.Fatalf("accepted=%t, want %t", len(c.indices) != 0, valid)
		}
	})
}
