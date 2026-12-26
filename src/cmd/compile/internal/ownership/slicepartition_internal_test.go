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

// Generate the two borrows independently. Vary the source headers,
// endpoint identity, proof of bounds and intervening writes, including
// writes to the locals that saved the views. For an accepted pair,
// compare the actual capacity intervals, not just the visible lengths.
func FuzzSlicePartition(f *testing.F) {
	initReleaseTestTypes()
	for i := 0; i < 16; i++ {
		f.Add(uint16(1<<i), uint8(i), uint8(15), uint8(9))
	}
	f.Add(uint16(0), uint8(0), uint8(0), uint8(0))
	pkg := types.NewPkg("ownership.partition", "partition")
	pos := src.NoXPos
	word := types.Types[types.TINT]
	slice := types.NewSlice(word)
	void := types.NewSignature(nil, nil, nil)
	f.Fuzz(func(t *testing.T, mask uint16, idx, size, extra uint8) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("work"), void)
		name := func(sym string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(sym), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			return x
		}
		s, h := name("s", slice), name("h", slice)
		i, j := name("i", word), name("j", word)
		if mask&1 == 0 {
			h = s
		}
		if mask&2 == 0 {
			j = i
		}
		p := ir.NewSliceExpr(pos, ir.OSLICE3, s, nil, i, i)
		q := ir.NewSliceExpr(pos, ir.OSLICE, h, j, nil, nil)
		if mask&4 != 0 {
			p.Max = nil
			p.SetOp(ir.OSLICE)
		}
		if mask&8 != 0 {
			q = ir.NewSliceExpr(pos, ir.OSLICE3, h, nil, j, j)
		}
		p.SetBounded(mask&16 == 0)
		q.SetBounded(mask&32 == 0)
		p.SetType(slice)
		q.SetType(slice)
		i.SetAddrtaken(mask&64 != 0)
		s.SetAddrtaken(mask&128 != 0)
		save := func(sym string, v *ir.SliceExpr) *ir.Name {
			x := name(sym, slice)
			as := ir.NewAssignStmt(pos, x, v)
			x.Defn, as.Def = as, true
			fn.Body = append(fn.Body, as)
			return x
		}
		a := save("a", p)
		for bit, x := range []*ir.Name{s, i, a} {
			if mask&(256<<bit) != 0 {
				fn.Body = append(fn.Body, ir.NewAssignStmt(pos, x, x))
			}
		}
		b := save("b", q)
		if mask&2048 != 0 {
			fn.Body = append(fn.Body, ir.NewAssignStmt(pos, b, a))
		}
		var left, right ir.Node = a, b
		if mask&4096 != 0 {
			left = p
		}
		if mask&8192 != 0 {
			right = q
		}
		if mask&16384 != 0 {
			left, right = right, left
		}
		c := checker{fn: fn}
		x, y := c.slicePartition(left), c.slicePartition(right)
		want := mask&0x3ff == 0 && (mask&1024 == 0 || left != a && right != a) && (mask&2048 == 0 || left != b && right != b)
		if x.disjoint(y, nil, callOrder{}) != want || y.disjoint(x, nil, callOrder{}) != want {
			t.Fatalf("mask %#x got %t want %t", mask, x.disjoint(y, nil, callOrder{}), want)
		}
		if !want {
			return
		}
		length := int(size)
		cut := int(idx) % (length + 1)
		data := make([]int, length, length+int(extra))
		u, v := data[:cut:cut], data[cut:]
		for k := range u[:cap(u)] {
			u[k] = 1
		}
		for _, w := range v[:cap(v)] {
			if w != 0 {
				t.Fatal("overlapping capacities")
			}
		}
	})
}

// Enumerate every subset of the six comparisons between zero, two
// cut points and a length. For each proof, try all concrete endpoints
// in a small domain that includes equal, negative and past-end cuts.
func TestPartitionGuards(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.guard", "guard")
	word := types.Types[types.TINT]
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(word))
	i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
	j := ir.NewNameAt(pos, pkg.Lookup("j"), word)
	left := ir.NewSliceExpr(pos, ir.OSLICE3, s, nil, i, i)
	mid := ir.NewSliceExpr(pos, ir.OSLICE3, s, i, j, j)
	right := ir.NewSliceExpr(pos, ir.OSLICE, s, j, nil, nil)
	for mask := range 1 << 6 {
		var c checker
		for bit, x := range []*ir.Name{i, j} {
			if mask&(1<<bit) != 0 {
				c.indices = append(c.indices, indexFact{x, nil})
			}
			if mask&(4<<bit) != 0 {
				c.limits = append(c.limits, sliceLimit{low: x, header: s})
			}
		}
		if mask&16 != 0 {
			c.limits = append(c.limits, sliceLimit{low: i, high: j})
		}
		if mask&32 != 0 {
			c.limits = append(c.limits, sliceLimit{low: j, high: i})
		}
		l, m, r := c.boundedInterval(left, s), c.boundedInterval(mid, s), c.boundedInterval(right, s)
		separate := (slicePartition{header: s, limit: i}).disjoint(slicePartition{header: s, low: j}, c.limits, callOrder{})
		if mask&25 == 25 && (!l || !m || !r || !separate) {
			t.Fatalf("complete guard %06b did not prove all three partitions", mask)
		}
		for n := range 5 {
			for x := -2; x <= 6; x++ {
				for y := -2; y <= 6; y++ {
					facts := 0
					for bit, holds := range []bool{0 <= x, 0 <= y, x <= n, y <= n, x <= y, y <= x} {
						if holds {
							facts |= 1 << bit
						}
					}
					if mask&^facts != 0 {
						continue
					}
					if l && (x < 0 || x > n) || m && (x < 0 || x > y || y > n) || r && (y < 0 || y > n) || separate && x > y {
						t.Fatalf("unsound guard %06b for i=%d, j=%d, len=%d", mask, x, y, n)
					}
				}
			}
		}
	}
}
