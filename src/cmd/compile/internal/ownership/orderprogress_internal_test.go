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

// Each branch replaces two counters simultaneously with a pair selected
// from {0, 3, x, y, x-1}, where x is known positive. The concrete system
// therefore stays in [0,3]^2. Check all 625 transition tables for cycles,
// including skipped steps, resets and transfers between counters.
func TestLoopRanks(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("ownership.ranks", "ranks")
	pos := src.NoXPos
	word := types.Types[types.TINT]
	sig := types.NewSignature(nil, nil, nil)
	for left := range 25 {
		for right := range 25 {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("step"), sig)
			local := func(name string) *ir.Name {
				x := ir.NewNameAt(pos, pkg.Lookup(name), word)
				x.Class, x.Curfn = ir.PPARAM, fn
				fn.Dcl = append(fn.Dcl, x)
				return x
			}
			i, j := local("i"), local("j")
			arm := func(x, y *ir.Name, code int) ir.Node {
				cond := ir.NewBinaryExpr(pos, ir.OGT, x, indexInt(0))
				cond.SetType(types.Types[types.TBOOL])
				prev := ir.NewBinaryExpr(pos, ir.OSUB, x, indexInt(1))
				prev.SetType(word)
				values := ir.Nodes{indexInt(0), indexInt(3), x, y, prev}
				update := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, y}, ir.Nodes{values[code/5], values[code%5]})
				return ir.NewIfStmt(pos, cond, ir.Nodes{update, ir.NewBranchStmt(pos, ir.OCONTINUE, nil)}, nil)
			}
			loop := ir.NewForStmt(pos, nil, nil, nil, ir.Nodes{arm(i, j, left), arm(j, i, right), ir.NewBranchStmt(pos, ir.OBREAK, nil)}, false)
			fn.Body = ir.Nodes{loop}
			if !RankedLoops(fn)[loop] {
				const decrement = 4*5 + 3
				if left == decrement && right == decrement {
					t.Fatal("missed decreasing pair")
				}
				continue
			}
			step := func(x, y, code int) (int, int) {
				values := [...]int{0, 3, x, y, x - 1}
				return values[code/5], values[code%5]
			}
			for start := range 16 {
				var visited [4][4]bool
				a, b := start/4, start%4
				for a != 0 || b != 0 {
					if visited[a][b] {
						t.Fatalf("admitted cycle for %d/%d at (%d,%d)", left, right, a, b)
					}
					visited[a][b] = true
					if a > 0 {
						a, b = step(a, b, left)
					} else {
						b, a = step(b, a, right)
					}
				}
			}
		}
	}
}
