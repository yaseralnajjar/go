// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
)

// Model a table of padded rows containing arrays of records. Compute
// the concrete byte addresses independently of the region algebra.
func FuzzNestedRegions(f *testing.F) {
	for i := uint64(0); i < 16; i++ {
		f.Add(i*0x10204081, (15-i)*0x40810201)
		f.Add(i, i)
	}
	f.Fuzz(func(t *testing.T, a, b uint64) {
		build := func(v uint64) (loan, map[int64]bool) {
			pick := func() int64 {
				n := int64(v & 3)
				v >>= 2
				return n
			}
			start, pad, tail := pick(), pick(), pick()
			rows, cols := 2+pick(), 2+pick()
			gap, length, field := pick(), 1+pick(), pick()
			record := gap + length + field
			row := cols * record
			pitch := (pad + row + tail) * (1 + pick())
			l := loan{lo: start, hi: start + (rows-1)*pitch + row, ranged: true,
				OwnershipPattern: ir.OwnershipPattern{Width: uint32(row), Stride: uint32(pitch)}}
			first, step := pick()%cols, 1+pick()
			last := first + (cols-1-first)/step*step
			r := interval(uint64(first), uint64(last))
			if first != last {
				r.step = uint64(step)
			}
			l = r.projectArray(l, row, record).project(record, gap, gap+length, length, 0)
			selected := make(map[int64]bool)
			for i := range rows {
				for j := first; j < cols; j += step {
					for k := range length {
						addr := start + i*pitch + j*record + gap + k
						selected[addr] = true
						if !l.overlaps(loan{lo: addr, hi: addr + 1}) {
							t.Fatalf("lost byte %d of %+v", addr, l)
						}
					}
				}
			}
			return l, selected
		}
		x, left := build(a)
		y, right := build(b)
		if again, _ := build(a); again != x {
			t.Fatal("the same projection changed identity")
		}
		if x.overlaps(y) != y.overlaps(x) {
			t.Fatalf("asymmetric intersection: %+v, %+v", x, y)
		}
		if !x.overlaps(y) {
			for addr := range left {
				if right[addr] {
					t.Fatalf("missed common byte %d of %+v and %+v", addr, x, y)
				}
			}
		}
	})
}

// Compare individual bytes with three nested axes. The outer window
// exceeds 64 KiB. Neither its trailing padding nor the header and tail
// of an inner row may be mistaken for a selected field.
func TestNestedWindows(t *testing.T) {
	const (
		cell    = 16
		columns = 1024
		header  = 8
		row     = header + columns*cell + 16
		rows    = 8
		plane   = rows * row
		pitch   = plane + 24
	)
	root := loan{lo: 0, hi: 2*pitch + plane, ranged: true, OwnershipPattern: ir.OwnershipPattern{Width: plane, Stride: pitch}}
	makeRegion := func(parity, field int64) loan {
		r := indexInterval{1, 7, 2}.projectArray(root, plane, row)
		r = r.project(row, header, header+columns*cell, columns*cell, 0)
		cols := indexInterval{uint64(parity), uint64(columns - 2 + parity), 2}
		return cols.projectArray(r, columns*cell, cell).project(cell, field, field+8, 8, 0)
	}
	even := makeRegion(0, 8)
	if even.overlaps(makeRegion(1, 8)) || even.overlaps(makeRegion(0, 0)) || !even.overlaps(makeRegion(0, 8)) {
		t.Fatal("failed to distinguish fields or columns")
	}
	for b := int64(0); b < root.hi; b++ {
		i := b % pitch / row
		j := b%pitch%row - header
		want := i < rows && i%2 == 1 && j >= 0 && j < columns*cell && j/cell%2 == 0 && j%cell >= 8
		if got := even.overlaps(loan{lo: b, hi: b + 1}); got != want {
			t.Fatalf("byte %d: got overlap %t, want %t", b, got, want)
		}
	}
}
