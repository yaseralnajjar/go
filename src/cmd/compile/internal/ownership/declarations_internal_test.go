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

// The last operand can invalidate the whole declaration. No earlier
// binding should have changed when the general assignment path takes over.
func TestBorrowDeclsForm(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.decls", "decls")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	array := types.NewArray(word, 4)
	types.CalcSize(array)
	local := func(name string, typ *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		x.Curfn, x.Class = fn, ir.PAUTO
		return x
	}
	for _, test := range []string{
		"valid", "mixed", "reordered", "hidden init", "unproved", "captured", "wrong type",
		"self reference", "existing", "extra init", "staged result", "synthetic destination",
		"synthetic array", "synthetic index",
	} {
		t.Run(test, func(t *testing.T) {
			p, x, i := local("p", ptr), local("x", array), local("i", word)
			a, b := local("a", ptr), local("b", ptr)
			switch test {
			case "staged result":
				p = local(".ownershipSlot1", ptr)
			case "synthetic destination":
				b = local("~result", ptr)
			case "synthetic array":
				x = local(".array", array)
			case "synthetic index":
				i = local(".index", word)
			}
			index := ir.NewIndexExpr(pos, x, i)
			index.SetType(word)
			index.SetTypecheck(1)
			index.SetBounded(true)
			addr := ir.NewAddrExpr(pos, index)
			addr.SetType(ptr)
			addr.SetTypecheck(1)
			as := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{a, b}, ir.Nodes{p, addr})
			as.Def = true
			a.Defn, b.Defn = as, as
			d1, d2 := ir.NewDecl(pos, ir.ODCL, a), ir.NewDecl(pos, ir.ODCL, b)
			as.SetInit(ir.Nodes{d1, d2})
			switch test {
			case "mixed":
				b.Defn = nil
			case "reordered":
				as.SetInit(ir.Nodes{d2, d1})
			case "hidden init":
				index.SetInit(ir.Nodes{ir.NewAssignStmt(pos, i, i)})
			case "unproved":
				index.SetBounded(false)
			case "captured":
				b.SetAddrtaken(true)
			case "wrong type":
				b.SetType(word)
			case "self reference":
				as.Rhs[1] = a
			case "existing":
				as.Def = false
			case "extra init":
				as.SetInit(ir.Nodes{d1, d2, ir.NewAssignStmt(pos, i, i)})
			}
			old := b.Defn
			fn.Body = ir.Nodes{as}
			lowerInitializers(fn, nil, new(ownerSlotPlan))
			if test != "valid" {
				if len(fn.Body) != 1 || fn.Body[0] != as || a.Defn != as || b.Defn != old {
					t.Fatal("partially rewrote declaration")
				}
				return
			}
			if len(fn.Body) != 2 {
				t.Fatalf("got %d statements", len(fn.Body))
			}
			for j, n := range fn.Body {
				init, ok := n.(*ir.AssignStmt)
				name := as.Lhs[j].(*ir.Name)
				if !ok || !init.Def || init.X != name || init.Y != as.Rhs[j] || name.Defn != init || init.Typecheck() != 1 ||
					len(init.Init()) != 1 || cap(init.Init()) != 1 || init.Init()[0] != as.Init()[j] {
					t.Fatalf("invalid binding %d", j)
				}
			}
		})
	}
}
