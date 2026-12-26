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

// Compare the compiler's graph with executions of a two-object program.
// Each branch may publish, write or skip. Two iterations suffice to expose
// a mutation across the backedge. Each root may be fresh on every trip.
func FuzzPublicationLifetime(f *testing.F) {
	initReleaseTestTypes()
	f.Add(uint8(0), []byte{1, 3})
	f.Add(uint8(1), []byte{1, 3})
	f.Add(uint8(2), []byte{3, 2, 4})
	f.Add(uint8(3), []byte{11, 23, 6})
	f.Fuzz(func(t *testing.T, reset uint8, code []byte) {
		if len(code) > 32 {
			return
		}
		pos := src.NoXPos
		pkg := types.NewPkg("ownership.lifetime", "lifetime")
		sig := types.NewSignature(nil, nil, nil)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), sig)
		op := ir.NewFunc(pos, pos, pkg.Lookup("event"), sig)
		gate := ir.NewNameAt(pos, pkg.Lookup("gate"), types.Types[types.TBOOL])
		gate.Class, gate.Curfn = ir.PAUTO, fn
		gate.SetAddrtaken(true)
		fn.Dcl = append(fn.Dcl, gate)
		var roots [2]*ir.Name
		var body ir.Nodes
		for i, name := range []string{"a", "b"} {
			x := ir.NewNameAt(pos, pkg.Lookup(name), types.NewPtr(types.Types[types.TINT]))
			roots[i] = x
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			def := ir.NewAssignStmt(pos, x, ir.NewNilExpr(pos, x.Type()))
			x.Defn = def
			if reset&(1<<i) != 0 {
				body.Append(def)
			} else {
				fn.Body.Append(def)
			}
		}
		var uses []publicationUse
		arm := func(n byte) ir.Nodes {
			if n == 0 {
				return nil
			}
			x := roots[(n-1)%2]
			if n <= 2 {
				dst := ir.NewStarExpr(pos, x)
				dst.SetType(x.Type().Elem())
				uses = append(uses, publicationUse{dst, x, false})
				return ir.Nodes{ir.NewAssignStmt(pos, dst, ir.NewInt(pos, 42))}
			}
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, op.Nname, ir.Nodes{x})
			uses = append(uses, publicationUse{call, x, true})
			return ir.Nodes{call}
		}
		for _, b := range code {
			body.Append(ir.NewIfStmt(pos, gate, arm(b%5), arm(b/5%5)))
		}
		fn.Body.Append(ir.NewForStmt(pos, nil, gate, nil, body, false))

		// Enumerate reachable pairs of published flags independently of IR.
		states := [4]bool{true}
		unsafe := false
		for range 2 {
			var start [4]bool
			for s, ok := range states {
				if ok {
					start[s&^int(reset)] = true
				}
			}
			states = start
			for _, b := range code {
				var next [4]bool
				for s, ok := range states {
					if !ok {
						continue
					}
					for _, a := range []byte{b % 5, b / 5 % 5} {
						after := s
						switch a {
						case 1, 2:
							unsafe = unsafe || s&(1<<(a-1)) != 0
						case 3, 4:
							after |= 1 << (a - 3)
						}
						next[after] = true
					}
				}
				states = next
			}
		}
		if got := mutablePublication(fn, uses) != nil; got != unsafe {
			t.Fatalf("reset %b, ops %v: rejected %v, reachable mutation %v", reset, code, got, unsafe)
		}
	})
}
