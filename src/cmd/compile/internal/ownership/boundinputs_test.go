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

// Introduce edits after a bound has been used. In particular, an
// assignment absent from the source must invalidate the earlier proof.
func TestBoundInputs(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("proof.inputs", "inputs")
	word := types.Types[types.TINT]
	for _, mode := range []string{"unchanged", "unused", "address", "parameter", "local", "definition", "prior store"} {
		t.Run(mode, func(t *testing.T) {
			param := types.NewField(pos, pkg.Lookup("n"), word)
			fn := ir.NewFunc(pos, pos, pkg.Lookup("sum"), types.NewSignature(nil, []*types.Field{param}, nil))
			n := ir.NewNameAt(pos, param.Sym, word)
			n.Class, n.Curfn = ir.PPARAM, fn
			param.Nname = n
			i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
			as := ir.NewAssignStmt(pos, i, n)
			as.Def = true
			i.Class, i.Curfn, i.Defn = ir.PAUTO, fn, as
			fn.Dcl = []*ir.Name{n, i}
			fn.Body = ir.Nodes{as}
			store := func(x *ir.Name) { fn.Body.Append(ir.NewAssignStmt(pos, x, ir.NewInt(pos, 1))) }
			var inputs boundInputs
			if mode == "prior store" {
				store(n)
				if inputs.unchanged(n) {
					t.Fatal("mutable parameter supplied a bound")
				}
				return
			}
			if !inputs.unchanged(n) || mode != "unused" && !inputs.unchanged(i) {
				t.Fatal("missing bound input")
			}
			switch mode {
			case "address":
				n.SetAddrtaken(true)
			case "parameter":
				store(n)
			case "unused", "local":
				store(i)
			case "definition":
				i.Defn = ir.NewAssignStmt(pos, i, n)
			}
			if inputs.verify(fn) != (mode == "unchanged" || mode == "unused") {
				t.Fatal("incorrect bound validation")
			}
		})
	}
}
