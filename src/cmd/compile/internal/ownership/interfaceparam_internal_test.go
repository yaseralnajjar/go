// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/types"
)

// Compare the worklist with transitive closure. Every slot needs
// exactly one concrete type among all of its reachable predecessors.
func FuzzInterfaceParams(f *testing.F) {
	initReleaseTestTypes()
	for _, edges := range []uint64{0, 1, 0x0204081020408001, 0x0102040810204080, 0x8040201008040201, ^uint64(0)} {
		f.Add(edges, uint8(1), uint8(0))
		f.Add(edges, uint8(85), uint8(170))
		f.Add(edges, uint8(0), uint8(0))
	}
	f.Fuzz(func(t *testing.T, edges uint64, pointers, values uint8) {
		values &^= pointers
		word := types.Types[types.TINT]
		ptr := types.NewPtr(word)
		params := make([]*interfaceParam, 8)
		for i := range params {
			p := new(interfaceParam)
			if pointers>>i&1 != 0 {
				p.concrete = ptr
			} else if values>>i&1 != 0 {
				p.concrete = word
			}
			params[i] = p
		}
		var inputs [8]uint8
		for i, p := range params {
			inputs[i] |= 1 << i
			for j, q := range params {
				if edges>>(i*8+j)&1 != 0 {
					p.forwards = append(p.forwards, q)
					inputs[j] |= 1 << i
				}
			}
		}
		for k := range inputs {
			for i := range inputs {
				if inputs[i]>>k&1 != 0 {
					inputs[i] |= inputs[k]
				}
			}
		}
		valid := true
		for _, src := range inputs {
			if (src&pointers != 0) == (src&values != 0) {
				valid = false
			}
		}
		got := resolveInterfaceParams(params) == nil
		if got != valid {
			t.Fatalf("edges %x, pointers %x, values %x: resolved %t, want %t", edges, pointers, values, got, valid)
		}
		if got {
			for i, p := range params {
				want := word
				if inputs[i]&pointers != 0 {
					want = ptr
				}
				if p.concrete != want {
					t.Fatalf("wrong type for parameter %d", i)
				}
			}
		}
	})
}
