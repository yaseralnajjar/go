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
			}
			if got := boundedAdvance(fn, loop); got != tc.valid {
				t.Fatalf("progress = %t, want %t", got, tc.valid)
			}
		})
	}
}
