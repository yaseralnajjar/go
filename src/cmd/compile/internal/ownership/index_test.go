// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math/bits"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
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

// Evaluate the expression in the source type over its entire domain.
// In particular, signed overflow can produce a negative index and an
// unsigned offset can wrap back to the start of the slice.
func FuzzIndexSpan(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("span.test", "span")
	for _, v := range []byte{0, 1, 3, 7, 127, 128, 255} {
		f.Add(v, byte(0), 255-v, false)
		f.Add(v, byte(2), byte(4), true)
	}
	f.Fuzz(func(t *testing.T, mask, shift, offset byte, reverse bool) {
		for _, kind := range []types.Kind{types.TINT8, types.TUINT8} {
			typ := types.Types[kind]
			lit := func(n byte) ir.Node {
				v := int64(n)
				if !typ.IsUnsigned() {
					v = int64(int8(n))
				}
				return ir.NewInt(src.NoXPos, v)
			}
			binary := func(op ir.Op, a, b ir.Node) ir.Node {
				if reverse && op != ir.ORSH {
					a, b = b, a
				}
				n := ir.NewBinaryExpr(src.NoXPos, op, a, b)
				n.SetType(typ)
				return n
			}
			x := ir.NewNameAt(src.NoXPos, pkg.Lookup("x"), typ)
			m := binary(ir.OAND, x, lit(mask))
			v := binary(ir.ORSH, m, ir.NewInt(src.NoXPos, int64(shift)))
			lo, hi := indexSpan(binary(ir.OADD, v, lit(offset)))
			for i := range 256 {
				got := uint64((byte(i)&mask)>>shift + offset)
				if !typ.IsUnsigned() {
					got = uint64((int8(i)&int8(mask))>>shift + int8(offset))
				}
				if got < lo || got > hi {
					t.Fatalf("%v input %d gives %d outside [%d,%d]", typ, i, got, lo, hi)
				}
			}
		}
	})
}

// A frozen range can bound an offset into another table. Compare the
// proof with every possible key. A reassigned key has no range fact.
func FuzzFrozenRange(f *testing.F) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("table.range", "tablerange")
	typ := types.NewSlice(types.Types[types.TINT])
	f.Add(uint8(3), uint8(4), int64(1), false)
	f.Add(uint8(3), uint8(3), int64(1), false)
	f.Add(uint8(3), uint8(4), int64(1), true)
	f.Add(uint8(255), uint8(255), int64(1<<63-1), false)
	f.Fuzz(func(t *testing.T, rows, width uint8, offset int64, reassigned bool) {
		src := ir.NewNameAt(pos, pkg.Lookup("rows"), typ)
		src.Class = ir.PEXTERN
		key := ir.NewNameAt(pos, pkg.Lookup("i"), types.Types[types.TINT])
		key.Class = ir.PAUTO
		loop := ir.NewRangeStmt(pos, key, nil, src, nil, true)
		key.Defn = loop
		lit := ir.NewCompLitExpr(pos, ir.OSLICELIT, typ, nil)
		lit.Len = int64(rows)
		c := checker{tables: frozenTables{src: {lit}}}
		if !reassigned {
			c.rangeBounds = map[*ir.Name]ir.Node{key: src}
		}
		mark := c.markBounds()
		c.rangeLengths(loop)
		sum := ir.NewBinaryExpr(pos, ir.OADD, key, ir.NewInt(pos, offset))
		sum.SetType(key.Type())
		r := &ir.OwnershipRange{High: int64(width) - 1}
		want := rows != 0 && !reassigned
		for i := range rows {
			if j := int64(i) + offset; j < 0 || j >= int64(width) {
				want = false
				break
			}
		}
		if got := c.provesRange(sum, r); got != want {
			t.Fatalf("range proof %v, want %v", got, want)
		}
		c.restoreBounds(mark)
		if c.provesRange(sum, r) {
			t.Fatal("range proof escaped the loop")
		}
	})
}

// Enumerate the complete product of two short intervals. Shift
// either interval up to the largest signed integer independently.
// Neither an unknown lower bound nor an initializer permits the proof.
func FuzzDifferenceRange(f *testing.F) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.difference", "difference")
	word := types.Types[types.TINT]
	x := ir.NewNameAt(pos, pkg.Lookup("x"), word)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), word)
	for _, flags := range []uint8{0, 1, 2, 3, 4, 8, 16} {
		f.Add(uint8(1), uint8(3), uint8(1), uint8(0), uint8(4), flags)
		f.Add(uint8(3), uint8(1), uint8(1), uint8(3), uint8(4), flags)
	}
	f.Fuzz(func(t *testing.T, left, dx, right, dy, width, flags uint8) {
		dx, dy = dx&7, dy&7
		base := func(v, n uint8, nearLimit bool) int64 {
			if nearLimit {
				return 1<<63 - 1 - int64(v) - int64(n)
			}
			return int64(v)
		}
		a, d := base(left, dx, flags&1 != 0), base(right, dy, flags&2 != 0)
		var c checker
		c.intLimits = []intLimit{{x: x, low: a, high: a + int64(dx)}, {x: y, low: d, high: d + int64(dy)}}
		sub := ir.NewBinaryExpr(pos, ir.OSUB, x, y)
		sub.SetType(word)
		if flags&4 != 0 {
			c.intLimits[0].low = -1
		}
		if flags&8 != 0 {
			c.intLimits[1].low = -1
		}
		if flags&16 != 0 {
			sub.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
		}
		want := flags&28 == 0
		for i := range dx + 1 {
			for j := range dy + 1 {
				k := (a + int64(i)) - (d + int64(j))
				if k < 0 || k >= int64(width) {
					want = false
				}
			}
		}
		if got := c.provesRange(sub, &ir.OwnershipRange{High: int64(width) - 1}); got != want {
			t.Fatalf("%v width %d flags %d: proof %t, want %t", c.intLimits, width, flags, got, want)
		}
	})
}

// Check both endpoints of a prefix proof against every loop iteration.
// A changed key has no range fact, and a wrapping sum must never pass.
func FuzzPrefixEnd(f *testing.F) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.prefix", "prefix")
	word := types.Types[types.TINT]
	for _, delta := range []int64{-1, 0, 1, 2, 1<<63 - 1} {
		f.Add(uint8(10), uint8(10), uint8(0), delta, false)
		f.Add(uint8(9), uint8(10), uint8(2), delta, false)
		f.Add(uint8(9), uint8(10), uint8(1), delta, true)
	}
	f.Fuzz(func(t *testing.T, count, size, low uint8, delta int64, changed bool) {
		base := ir.NewNameAt(pos, pkg.Lookup("buf"), types.NewArray(word, int64(size)))
		key := ir.NewNameAt(pos, pkg.Lookup("i"), word)
		sum := ir.NewBinaryExpr(pos, ir.OADD, key, ir.NewInt(pos, delta))
		sum.SetType(word)
		n := ir.NewSliceExpr(pos, ir.OSLICEARR, base, ir.NewInt(pos, int64(low)), sum, nil)
		var c checker
		if !changed {
			c.rangeBounds = map[*ir.Name]ir.Node{key: ir.NewInt(pos, int64(count))}
		}
		c.viewExtent(n)
		want := count > 0 && !changed
		for i := range count {
			if end := int64(i) + delta; end < int64(low) || end > int64(size) {
				want = false
				break
			}
		}
		if n.Bounded() != want {
			t.Fatalf("bound %v, want %v", n.Bounded(), want)
		}
	})
}
