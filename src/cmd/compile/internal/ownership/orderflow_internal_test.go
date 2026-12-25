// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Run concrete Go ints, including wrapping operations, alongside the
// abstract transfer functions. Every retained relation must hold for
// the actual values. An unsigned subtraction gives the exact magnitude
// even for a difference between MinInt and MaxInt.
func FuzzSliceOrder(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.order", "order")
	word := types.Types[types.TINT]
	i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
	j := ir.NewNameAt(pos, pkg.Lookup("j"), word)
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(word))
	length := ir.NewUnaryExpr(pos, ir.OLEN, s)
	length.SetType(word)
	operands := []ir.Node{indexInt(0), i, j, length}
	// Include constants on either side of the clipping threshold
	// and within one increment of machine overflow.
	v := orderVars{
		locals:  map[*ir.Name]int{i: 1, j: 2, s: 3},
		lengths: map[int64]int{1: 4, 11: 5, 22: 6, math.MaxInt - 1: 7, math.MaxInt: 8},
	}
	for _, start := range []int{math.MinInt, -2, -1, 0, 1, 2, math.MaxInt - 1, math.MaxInt} {
		f.Add(start, 1, 4, []byte{1, 6, 11, 16, 21, 26, 31, 36, 41, 46, 51, 56, 61, 64, 69, 74, 79, 89, 94, 99, 104, 109, 114, 119, 124})
	}
	f.Fuzz(func(t *testing.T, a, b, n int, program []byte) {
		values := [...]int{0, a, b, n & math.MaxInt, 1, 11, 22, math.MaxInt - 1, math.MaxInt}
		state := v.initial()
		for pc, op := range program[:min(len(program), 128)] {
			x, y := op&3, op>>2&3
			old := state
			switch op >> 4 & 7 {
			case 0, 1, 2:
				code := []ir.Op{ir.OLT, ir.OLE, ir.OEQ}[op>>4&7]
				yes := []bool{values[x] < values[y], values[x] <= values[y], values[x] == values[y]}[op>>4&7]
				state = v.branch(state, ir.NewBinaryExpr(pos, code, operands[x], operands[y]), yes)
			case 3:
				state = v.transfer(state, ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{i, j}, ir.Nodes{operands[x], operands[y]}))
				values[1], values[2] = values[x], values[y]
			case 4, 5:
				dst := 1 + x%2
				code := ir.OADD
				// Exercise positive and negative offsets on both sides of
				// the finite domain, including machine integer wraparound.
				offset := int(x) + 1
				if pc+1 < len(program) {
					offset = int(int8(program[pc+1]) % 7)
				}
				delta := offset
				if op&16 != 0 {
					code = ir.OSUB
					delta = -offset
				}
				rhs := ir.NewBinaryExpr(pos, code, operands[y], indexInt(int64(offset)))
				rhs.SetType(word)
				state = v.transfer(state, ir.NewAssignStmt(pos, operands[dst], rhs))
				values[dst] = values[y] + delta
			case 6:
				if x != 0 {
					divisor := int64(1 + x)
					rhs := ir.NewBinaryExpr(pos, ir.ODIV, operands[y], indexInt(divisor))
					rhs.SetType(word)
					state = v.transfer(state, ir.NewAssignStmt(pos, i, rhs))
					values[1] = values[y] / int(divisor)
					break
				}
				state = v.transfer(state, ir.NewAssignStmt(pos, s, nil))
				values[3] = 0
			case 7:
				if x != 0 && values[3] > 0 {
					// A successful range step overwrites the key. Check
					// both ends of the interval and arbitrary interiors.
					state = v.transfer(state, ir.NewAssignStmt(pos, i, nil))
					state = state.constrain(0, 1, 0).constrain(1, 3, -1)
					switch x {
					case 1:
						values[1] = 0
					case 2:
						values[1] = values[3] - 1
					case 3:
						values[1] = int(uint(values[2]) % uint(values[3]))
					}
					break
				}
				values[1] = int(y)*11 - 1
				if x != 0 {
					values[1] = values[4+int(y)]
				}
				state = v.transfer(state, ir.NewAssignStmt(pos, i, indexInt(int64(values[1]))))
			}
			if op&128 != 0 {
				state.join(old)
			}
			for u, m := range values {
				for w, n := range values {
					d := state.get(u, w)
					if d == noOrder {
						continue
					}
					if m > n && (d < 0 || uint(m)-uint(n) > uint(d)) || m <= n && d < 0 && uint(n)-uint(m) < uint(-d) {
						t.Fatalf("step %d values %v imply false bound %d-%d <= %d", pc, values, u, w, d)
					}
				}
			}
		}
	})
}

func TestOrderLimitSteps(t *testing.T) {
	for _, limit := range []int64{1, 4096, math.MaxInt64 - 3, math.MaxInt64 - 1, math.MaxInt64} {
		v := orderVars{lengths: map[int64]int{limit: 1}}
		s := v.initial()
		for step := int8(1); step < noOrder; step++ {
			got := v.shift(s, 1, step).id >= 0
			if want := limit <= math.MaxInt64-int64(step); got != want {
				t.Errorf("shift(%d,%d) = %t, want %t", limit, step, got, want)
			}
		}
	}
}
