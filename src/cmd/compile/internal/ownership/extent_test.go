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

// Evaluate a tree of comparisons independently. Every fact emitted for
// the taken edge must hold, even if the expression repeats a variable
// or the other side of a short circuit is false.
func FuzzEdgeLengths(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("length.test", "length")
	pos := src.NoXPos
	typ := types.NewSlice(types.Types[types.TUINT8])
	x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), typ)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("guard"), types.NewSignature(nil, nil, nil))
	x.Curfn, y.Curfn = fn, fn
	f.Add([]byte{0, 1, 0, 2, 1, 0, 3, 1, 128}, int64(0), int64(2))
	f.Add([]byte{4, 0, 9, 255, 1, 2, 0, 1, 5, 255, 7, 6}, int64(1<<63-1), int64(0))
	f.Fuzz(func(t *testing.T, buf []byte, a, b int64) {
		if len(buf) < 3 || a < 0 || b < 0 {
			return
		}
		var cond ir.Node
		var result bool
		for i := 0; i+2 < len(buf) && i < 96; i += 3 {
			bits := buf[i]
			p, n := x, a
			if bits&1 != 0 {
				p, n = y, b
			}
			k := int64(buf[i+1])
			switch buf[i+2] & 3 {
			case 1:
				k = n
			case 2:
				k = n - 1
			case 3:
				k = 1<<63 - 1
			}
			var rhs ir.Node = ir.NewInt(pos, k)
			if bits&32 != 0 {
				q := y
				k = b
				if p == y {
					q, k = x, a
				}
				rhs = ir.NewUnaryExpr(pos, ir.OLEN, q)
			}
			op := (bits >> 1) % 6
			cmp := [...]ir.Op{ir.OLT, ir.OLE, ir.OGE, ir.OGT, ir.OEQ, ir.ONE}[op]
			v := [...]bool{n < k, n <= k, n >= k, n > k, n == k, n != k}[op]
			test := ir.NewBinaryExpr(pos, cmp, ir.NewUnaryExpr(pos, ir.OLEN, p), rhs)
			switch {
			case cond == nil:
				cond, result = test, v
			case bits&64 == 0:
				cond, result = ir.NewLogicalExpr(pos, ir.OANDAND, cond, test), result && v
			default:
				cond, result = ir.NewLogicalExpr(pos, ir.OOROR, cond, test), result || v
			}
			if bits&128 != 0 {
				cond, result = ir.NewUnaryExpr(pos, ir.ONOT, cond), !result
			}
		}
		c := checker{fn: fn, rangeBounds: make(map[*ir.Name]ir.Node)}
		c.edgeLengths(cond, result, func(p *ir.Name, limit int64) {
			if p != x && p != y || p == x && a < limit || p == y && b < limit {
				t.Fatalf("x=%d y=%d %v is %t, inferred len(%v) >= %d", a, b, cond, result, p, limit)
			}
		})
		for _, pair := range c.lengthOrder {
			if pair == (lengthPair{x, y}) && a <= b || pair == (lengthPair{y, x}) && b <= a {
				continue
			}
			t.Fatalf("x=%d y=%d %v is %t, inferred len(%v) <= len(%v)", a, b, cond, result, pair.short, pair.long)
		}
	})
}
