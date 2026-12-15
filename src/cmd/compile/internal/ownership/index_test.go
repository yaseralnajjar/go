// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math/bits"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// An unsigned value after a right shift spans [0, 2^(width-shift)).
// A signed one can still be -1. With a constant mask the all-ones input
// attains the mask itself. Check both sides of every inferred bound.
func FuzzTableIndex(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("index.test", "index")
	for _, n := range []int64{0, 1, 7, 8, 255, 256, 65536, 1<<63 - 1} {
		f.Add(n, uint8(64-bits.Len64(uint64(n))), n-1)
	}
	f.Fuzz(func(t *testing.T, length int64, shift uint8, mask int64) {
		for _, k := range []types.Kind{types.TINT8, types.TUINT8, types.TINT16, types.TUINT16, types.TINT32, types.TUINT32, types.TINT64, types.TUINT64} {
			typ := types.Types[k]
			width := int(typ.Size() * 8)
			x := ir.NewNameAt(src.NoXPos, pkg.Lookup("x"), typ)
			expr := func(op ir.Op, a, b ir.Node) ir.Node {
				n := ir.NewBinaryExpr(src.NoXPos, op, a, b)
				n.SetType(typ)
				return n
			}
			check := func(n ir.Node, want bool) {
				if got := indexFits(n, length); got != want {
					t.Fatalf("%v, %v, length %d: indexFits = %t, want %t", typ, n, length, got, want)
				}
			}
			fits := func(count int) bool {
				return length > 0 && typ.IsUnsigned() && bits.Len64(uint64(length)) > width-count
			}
			check(x, fits(0))
			check(expr(ir.ORSH, x, ir.NewInt(src.NoXPos, int64(shift))), fits(int(shift)))
			m := mask << (64 - width) >> (64 - width)
			if typ.IsUnsigned() && m < 0 {
				continue
			}
			lit := ir.NewInt(src.NoXPos, m)
			check(expr(ir.OAND, x, lit), m >= 0 && m < length)
			check(expr(ir.OAND, lit, x), m >= 0 && m < length)
			s := ir.NewInt(src.NoXPos, int64(shift))
			want := fits(int(shift)) || m >= 0 && length > 0 && m>>shift < length
			check(expr(ir.ORSH, expr(ir.OAND, x, lit), s), want)
			check(expr(ir.ORSH, expr(ir.OAND, lit, x), s), want)
		}
	})
}
