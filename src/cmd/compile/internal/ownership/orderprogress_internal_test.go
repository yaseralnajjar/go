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

// A scan either consumes a separator or advances through a run.
// The inner loop can execute zero times. It stalls the outer loop
// exactly when a byte satisfies neither of the two progress tests.
func TestScanRanks(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("ownership.scanranks", "scanranks")
	pos := src.NoXPos
	word, text, bit := types.Types[types.TINT], types.Types[types.TSTRING], types.Types[types.TBOOL]
	type test struct {
		value byte
		equal bool
	}
	matches := func(x test, c byte) bool { return (x.value == c) == x.equal }
	var tests []test
	for c := range byte(4) {
		tests = append(tests, test{c, true}, test{c, false})
	}
	for _, outer := range tests {
		for _, inner := range tests {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("scan"), types.NewSignature(nil, nil, nil))
			s := ir.NewNameAt(pos, pkg.Lookup("s"), text)
			i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
			i.Curfn, i.Class = fn, ir.PAUTO
			s.Curfn, s.Class = fn, ir.PPARAM
			fn.Dcl = append(fn.Dcl, s, i)
			compare := func(op ir.Op, x, y ir.Node) ir.Node {
				cond := ir.NewBinaryExpr(pos, op, x, y)
				cond.SetType(bit)
				return cond
			}
			more := func() ir.Node {
				n := ir.NewUnaryExpr(pos, ir.OLEN, s)
				n.SetType(word)
				return compare(ir.OLT, i, n)
			}
			check := func(c test) ir.Node {
				b := ir.NewIndexExpr(pos, s, i)
				b.SetType(types.Types[types.TUINT8])
				op := ir.ONE
				if c.equal {
					op = ir.OEQ
				}
				return compare(op, b, ir.NewBasicLit(pos, b.Type(), constant.MakeInt64(int64(c.value))))
			}
			step := func() ir.Node { return ir.NewAssignOpStmt(pos, ir.OADD, i, indexInt(1)) }
			skip := ir.NewIfStmt(pos, check(outer), ir.Nodes{step(), ir.NewBranchStmt(pos, ir.OCONTINUE, nil)}, nil)
			cond := ir.NewLogicalExpr(pos, ir.OANDAND, more(), check(inner))
			cond.SetType(bit)
			run := ir.NewForStmt(pos, nil, cond, nil, ir.Nodes{step()}, false)
			scan := ir.NewForStmt(pos, ir.NewAssignStmt(pos, i, indexInt(0)), more(), nil, ir.Nodes{skip, run}, false)
			fn.Body = ir.Nodes{scan}
			ranks := RankedLoops(fn)
			if !ranks[run] {
				t.Fatalf("missed strictly advancing scan %v %v", outer, inner)
			}
			if !ranks[scan] {
				if outer.value == inner.value && outer.equal != inner.equal {
					t.Fatalf("missed complementary tests %v %v", outer, inner)
				}
				continue
			}
			for c := range 256 {
				if !matches(outer, byte(c)) && !matches(inner, byte(c)) {
					t.Fatalf("accepted zero progress for %v %v on byte %d", outer, inner, c)
				}
			}
		}
	}
}
