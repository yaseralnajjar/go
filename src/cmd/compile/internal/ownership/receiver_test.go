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

// Compare the field intersection test with a byte map. Use nine fields
// spanning two mask bytes, with internal and trailing alignment padding.
func FuzzReceiverIntersection(f *testing.F) {
	initReleaseTestTypes()
	const size = 56
	words := [...]types.Kind{types.TUINT8, types.TUINT64, types.TUINT8, types.TUINT16, types.TUINT32, types.TUINT64, types.TUINT8, types.TUINT64, types.TUINT16}
	offsets := [...]int{0, 8, 16, 18, 20, 24, 32, 40, 48}
	widths := [...]int{1, 8, 1, 2, 4, 8, 1, 8, 2}
	var fields []*types.Field
	for _, kind := range words {
		fields = append(fields, types.NewField(src.NoXPos, nil, types.Types[kind]))
	}
	typ := types.NewStruct(fields)
	sym := types.NewPkg("intersection.test", "intersection").Lookup("p")
	if typ.Size() != size {
		f.Fatalf("unexpected size %d", typ.Size())
	}
	for i, field := range fields {
		if field.Offset != int64(offsets[i]) {
			f.Fatalf("field %d offset %d", i, field.Offset)
		}
	}
	for _, seed := range [][3]uint16{{0, 0, 1}, {1, 1, 8}, {2, 15, 16}, {4, 16, 16}, {0x100, 49, 50}, {0x101, 8, 40}, {0x1ff, 50, 56}, {0x101, 55, 57}} {
		f.Add(seed[0], uint8(seed[1]), uint8(seed[2]), true)
	}
	f.Fuzz(func(t *testing.T, bits uint16, start, end uint8, ptr bool) {
		el := typ
		if ptr {
			el = types.NewPtr(typ)
		}
		root := ir.NewNameAt(src.NoXPos, sym, el)
		// A field mask belongs to the pointer receiver at the call
		// site. Its storage root may itself be a value.
		recv := argument{loan: whole(root), at: root}
		if !ptr {
			addr := ir.NewAddrExpr(src.NoXPos, root)
			addr.SetType(types.NewPtr(typ))
			recv.at = addr
		}
		bits &= 511
		var used [size]bool
		if bits == 0 {
			for i := range used {
				used[i] = true
			}
		} else {
			recv.fields = []byte{byte(bits), byte(bits >> 8)}
			for i, offset := range offsets {
				if bits&(1<<i) != 0 {
					for j := range widths[i] {
						used[offset+j] = true
					}
				}
			}
		}
		lo, hi := int(start)%(size+1), int(end)%(size+2)
		arg := argument{loan: whole(root)}
		want := hi > size
		if want {
			arg.loan = arg.unknown()
		} else {
			if hi < lo {
				lo, hi = hi, lo
			}
			arg.lo, arg.hi = int64(lo), int64(hi)
			for _, hit := range used[lo:hi] {
				want = want || hit
			}
		}
		if recv.intersects(arg) != want || arg.intersects(recv) != want {
			t.Fatalf("mask %#x, interval [%d,%d), want overlap %v", bits, arg.lo, arg.hi, want)
		}
		// Without the receiver type even padding must be treated as
		// part of the loan. Never infer a layout from the root alone.
		recv.at = nil
		full := hi > size || hi > lo
		if recv.intersects(arg) != full || arg.intersects(recv) != full {
			t.Fatal("missing receiver narrowed the loan")
		}
	})
}
