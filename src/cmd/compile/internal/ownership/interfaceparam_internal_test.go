// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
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

// Compare retained declarations with the transitive closure of a
// reference graph. Edges include hidden operands and pending methods.
func FuzzHelperReachability(f *testing.F) {
	initReleaseTestTypes()
	for _, edges := range []uint64{0, 1, 0x0180402010080402, 0x0204081020408001, 0x8040201008040201, ^uint64(0)} {
		f.Add(edges, uint8(0), uint64(0))
		f.Add(edges, uint8(1), ^uint64(0))
		f.Add(edges, uint8(42), uint64(0x5555555555555555))
	}
	pos := src.NoXPos
	pkg := types.NewPkg("helper.reach", "reach")
	sig := types.NewSignature(nil, nil, nil)
	f.Fuzz(func(t *testing.T, edges uint64, roots uint8, hidden uint64) {
		var funcs [8]*ir.Func
		var paths [8]uint8
		for i := range funcs {
			funcs[i] = ir.NewFunc(pos, pos, pkg.Lookup(string(rune('a'+i))), sig)
			paths[i] = uint8(edges>>(8*i)) | 1<<i
		}
		p := ir.NewPackage(true)
		candidates := make(map[*ir.Func]bool)
		for i, fn := range funcs {
			p.Funcs = append(p.Funcs, fn)
			candidates[fn] = roots>>i&1 == 0
			for j, target := range funcs {
				bit := uint64(1) << (8*i + j)
				if edges&bit == 0 {
					continue
				}
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, nil)
				if hidden&bit != 0 {
					call.Fun = fn.Nname
					if (i+j)%2 == 0 {
						call.KeepAlive = []*ir.Name{target.Nname}
					} else {
						call.SetOp(ir.OCALLINTER)
						if p.OwnershipMethodCalls == nil {
							p.OwnershipMethodCalls = make(map[*ir.CallExpr]*ir.Func)
						}
						p.OwnershipMethodCalls[call] = target
					}
				}
				fn.Body = append(fn.Body, call)
			}
		}
		for k := range paths {
			for i := range paths {
				if paths[i]>>k&1 != 0 {
					paths[i] |= paths[k]
				}
			}
		}
		var live uint8
		for i, row := range paths {
			if roots>>i&1 != 0 {
				live |= row
			}
		}
		var want []*ir.Func
		for i, fn := range funcs {
			if live>>i&1 != 0 {
				want = append(want, fn)
			}
		}
		discardUnreferenced(p, func(fn *ir.Func) bool { return candidates[fn] })
		if !slices.Equal(p.Funcs, want) {
			t.Fatalf("edges %x roots %x hidden %x: got %v, want %v", edges, roots, hidden, p.Funcs, want)
		}
	})
}

// Check the directional copy solver against reachability, independently
// of declaration order, duplicate edges, and the shape of cycles.
func FuzzReceiverSets(f *testing.F) {
	initReleaseTestTypes()
	for _, edges := range []uint64{0, 1, 0x0102040810204080, 0x0204081020408001, ^uint64(0)} {
		for _, kinds := range []uint32{0, 0x32103210, 0x43210432, 0x55555555, 5} {
			f.Add(edges, kinds)
		}
	}
	f.Fuzz(func(t *testing.T, edges uint64, kinds uint32) {
		word := types.Types[types.TINT]
		choices := []*types.Type{word, types.Types[types.TUINT], types.Types[types.TINT8], types.Types[types.TUINT16], types.Types[types.TINT32], types.NewPtr(word)}
		sets := make([]*receiverSet, 8)
		var reachable [8]uint8
		for i := range sets {
			typ := choices[int(kinds>>(4*i)&15)%len(choices)]
			sets[i] = &receiverSet{types: []*types.Type{typ}}
			reachable[i] = uint8(edges>>(8*i)) | 1<<i
		}
		for i, s := range sets {
			for j, dst := range sets {
				if edges>>(8*i+j)&1 != 0 {
					s.copies = append(s.copies, dst)
				}
			}
		}
		for k := range sets {
			for i := range sets {
				if reachable[i]>>k&1 != 0 {
					reachable[i] |= reachable[k]
				}
			}
		}
		valid := true
		var want [8]map[*types.Type]bool
		for j := range sets {
			w := make(map[*types.Type]bool)
			for i, s := range sets {
				if reachable[i]>>j&1 != 0 {
					w[s.types[0]] = true
				}
			}
			if len(w) > 4 || len(w) > 1 && w[choices[5]] {
				valid = false
			}
			want[j] = w
		}
		if got := resolveReceivers(sets) == nil; got != valid {
			t.Fatalf("edges %x, types %x: resolved %t, want %t", edges, kinds, got, valid)
		}
		if !valid {
			return
		}
		for i, s := range sets {
			for _, typ := range s.types {
				if !want[i][typ] {
					t.Fatalf("slot %d: unexpected or duplicate %v", i, typ)
				}
				delete(want[i], typ)
			}
			if len(want[i]) != 0 {
				t.Fatalf("slot %d: missing %v", i, want[i])
			}
		}
	})
}
