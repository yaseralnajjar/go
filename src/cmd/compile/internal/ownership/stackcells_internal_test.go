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

// Compare the interval walk with all possible bytes selected by each
// address. Use unrelated array lengths, field widths and alignments.
// The two indices need not have the same value even if they share a name.
func FuzzStackCells(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.stackcells", "stackcells")
	array := types.NewArray(types.Types[types.TUINT8], 128)
	types.CalcSize(array)
	x := ir.NewNameAt(pos, pkg.Lookup("x"), array)
	i := ir.NewNameAt(pos, pkg.Lookup("i"), types.Types[types.TINT])
	f.Add([]byte{0, 15, 7, 0, 7, 0, 15, 7, 8, 7})
	f.Add([]byte{0, 63, 1, 63, 0, 127, 0, 0, 0, 0})
	f.Add([]byte{0, 127, 0, 127, 0, 0, 0, 127, 0, 0})
	f.Add([]byte{3, 5, 4, 2, 3, 1, 8, 2, 0, 6})
	f.Add([]byte{0, 15, 7, 3, 1, 0, 0, 0, 15, 7, 3, 1, 0, 2})
	f.Add([]byte{0, 63, 63, 0, 1, 1, 0, 127, 0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) != 10 && len(data) != 14 {
			return
		}
		model := func(v []byte) (stackCells, [128]bool) {
			start := int(v[0]) % 128
			step := 1 + int(v[1])%(128-start)
			count := 1 + int(v[2])%((128-start)/step)
			offset := int(v[3]) % step
			width := 1 + int(v[4])%(step-offset)
			slot := ir.OwnershipSlotBorrow{Root: x, Lo: int64(start), Hi: int64(start + count*step), Index: i, Stride: int64(step), Offset: int64(offset)}
			if count == 1 && v[0]&128 != 0 {
				slot = ir.OwnershipSlotBorrow{Root: x, Lo: int64(start + offset), Hi: int64(start + offset + width)}
			}
			cells := slotCells(slot, int64(width))
			if cells.stride == 0 {
				t.Fatal("lost a valid slot")
			}
			lo, hi, delta := 0, count-1, 1
			if len(v) == 7 {
				lo = int(v[5]) % count
				hi = lo + int(v[6])%(count-lo)
				if cells.restrict(interval(0, uint64(count))) != cells || cells.restrict(interval(1, 0)) != cells ||
					cells.restrict(interval(1, 1<<63)) != cells {
					t.Fatalf("invalid bound narrowed %+v", cells)
				}
				delta = 1 + int(v[6]>>4)%(hi-lo+1)
				hi -= (hi - lo) % delta
				r := interval(uint64(lo), uint64(hi))
				if hi != lo {
					r.step = uint64(delta)
				}
				cells = cells.restrict(r)
			}
			var bytes [128]bool
			for k := lo; k <= hi; k += delta {
				for j := range width {
					bytes[start+k*step+offset+j] = true
				}
			}
			return cells, bytes
		}
		mid := len(data) / 2
		a, left := model(data[:mid])
		b, right := model(data[mid:])
		want := true
		for j := range left {
			if left[j] && right[j] {
				want = false
				break
			}
		}
		if a.disjoint(b) != want || b.disjoint(a) != want {
			t.Fatalf("ranges %+v and %+v: want disjoint=%t", a, b, want)
		}
	})
}

func TestStackCellsInvalid(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("ownership.stackinvalid", "stackinvalid")
	array := types.NewArray(types.Types[types.TUINT8], 128)
	types.CalcSize(array)
	x := ir.NewNameAt(src.NoXPos, pkg.Lookup("x"), array)
	i := ir.NewNameAt(src.NoXPos, pkg.Lookup("i"), types.Types[types.TINT])
	for _, tc := range []struct{ lo, hi, stride, offset, width int64 }{
		{-1, 7, 4, 0, 1}, {0, 129, 3, 0, 1}, {2, 2, 1, 0, 1}, {0, 16, 0, 0, 1},
		{0, 16, -1, 0, 1}, {0, 16, 3, 0, 1}, {0, 16, 8, -1, 1}, {0, 16, 8, 7, 2},
		{0, 16, 8, 0, 0}, {0, 16, 8, 0, 9}, {0, 16, 8, 1 << 62, 1},
	} {
		slot := ir.OwnershipSlotBorrow{Root: x, Lo: tc.lo, Hi: tc.hi, Stride: tc.stride, Offset: tc.offset, Index: i}
		got := slotCells(slot, tc.width)
		known := stackCells{127, 128, 1, 1}
		if got != (stackCells{}) || known.disjoint(got) || got.disjoint(known) {
			t.Errorf("invalid slot %+v established disjointness", tc)
		}
	}
}

// Changing a field under a variable index keeps the root, index,
// enclosing interval and element type. Verify that the frozen borrow
// still detects the changed location after escape analysis.
func TestStackCellsProjection(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.stackproject", "stackproject")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
	elem := types.Types[types.TINT64]
	a, b := types.NewField(pos, pkg.Lookup("A"), elem), types.NewField(pos, pkg.Lookup("B"), elem)
	row := types.NewStruct([]*types.Field{a, b})
	array := types.NewArray(row, 4)
	types.CalcSize(array)
	x := ir.NewNameAt(pos, pkg.Lookup("x"), array)
	i := ir.NewNameAt(pos, pkg.Lookup("i"), types.Types[types.TINT])
	x.Curfn, i.Curfn, x.Class, i.Class = fn, fn, ir.PAUTO, ir.PAUTO
	idx := ir.NewIndexExpr(pos, x, i)
	idx.SetType(row)
	field := func(n ir.Node, op ir.Op, f *types.Field) *ir.SelectorExpr {
		s := ir.NewSelectorExpr(pos, op, n, f.Sym)
		s.Selection = f
		s.SetType(f.Type)
		return s
	}
	left, right := stackRegion(field(idx, ir.ODOT, a), x), stackRegion(field(idx, ir.ODOT, b), x)
	if left.Index != i || left.Stride != 16 || left.Offset != 0 || right.Offset != 8 || left == right || stackLoan(left) != stackLoan(right) {
		t.Fatalf("lost a field or changed its lifetime: %+v, %+v", left, right)
	}
	p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewPtr(row))
	p.Curfn, p.Class = fn, ir.PAUTO
	parent := stackRegion(idx, x)
	part := stackRegion(field(p, ir.ODOTPTR, b), nil)
	if got := projectSlot(parent, part); got != right {
		t.Fatalf("pointer path yielded %+v, want %+v", got, right)
	}
}
