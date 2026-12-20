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

// Rebuild the reader's normal form for a checked substring. Even a
// mismatch after the slice must leave the copy without a bounds proof.
func TestViewInlineAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	str := types.Types[types.TSTRING]
	pkg := types.NewPkg("viewinline.test", "viewinline")
	for _, tc := range []string{"valid", "input", "source", "limit", "guard", "return", "cleanup", "late result", "exit", "alias", "unproven", "shadow", "hidden"} {
		t.Run(tc, func(t *testing.T) {
			f := types.NewField(pos, pkg.Lookup("s"), str)
			callee := ir.NewFunc(pos, pos, pkg.Lookup("tail"), types.NewSignature(nil, []*types.Field{f}, []*types.Field{types.NewField(pos, nil, str)}))
			callee.DeclareParams(true)
			callee.Inl = &ir.Inline{}
			s := callee.Dcl[0]
			cond := func(v ir.Node) *ir.BinaryExpr {
				l := ir.NewUnaryExpr(pos, ir.OLEN, v)
				l.SetType(types.Types[types.TINT])
				c := ir.NewBinaryExpr(pos, ir.OGT, l, ir.NewInt(pos, 0))
				c.SetType(types.Types[types.TBOOL])
				return c
			}
			tail := func(x *ir.Name) *ir.SliceExpr {
				v := ir.NewSliceExpr(pos, ir.OSLICESTR, x, ir.NewInt(pos, 1), nil, nil)
				v.SetType(str)
				return v
			}
			checked := tail(s)
			checked.SetBounded(true)
			callee.Body = ir.Nodes{
				ir.NewIfStmt(pos, cond(s), ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{checked})}, nil),
				ir.NewReturnStmt(pos, ir.Nodes{s}),
			}
			caller := ir.NewFunc(pos, pos, pkg.Lookup("caller"), types.NewSignature(nil, nil, nil))
			local := func(id string) *ir.Name {
				v := ir.NewNameAt(pos, pkg.Lookup(id), str)
				v.Class, v.Curfn = ir.PAUTO, caller
				return v
			}
			x, p, r := local("x"), local("p"), local("r")
			p.SetInlFormal(true)
			r.SetInlFormal(true)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, callee.Nname, ir.Nodes{x})
			call.SetType(str)
			bind := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{p}, ir.Nodes{x})
			bind.Def = true
			bind.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, p)})
			p.Defn = bind
			exit := pkg.Lookup("done")
			store := func(v ir.Node) *ir.AssignListStmt {
				return ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{r}, ir.Nodes{v})
			}
			jump := func() *ir.BranchStmt { return ir.NewBranchStmt(pos, ir.OGOTO, exit) }
			copied := tail(p)
			early, late := store(copied), store(p)
			branch := ir.NewIfStmt(pos, cond(p), ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{early, jump()})}, nil)
			last := jump()
			body := ir.Nodes{branch, ir.NewBlockStmt(pos, ir.Nodes{late, last}), ir.NewLabelStmt(pos, exit)}
			inl := ir.NewInlinedCallExpr(pos, body, ir.Nodes{r})
			inl.SetType(str)
			inl.SetInit(ir.Nodes{bind, ir.NewDecl(pos, ir.ODCL, r), ir.NewAssignStmt(pos, r, nil), ir.NewInlineMarkStmt(pos, 0)})
			locals := []*ir.Name{p, r}
			switch tc {
			case "input":
				bind.Rhs[0] = r
			case "source":
				copied.X = x
			case "limit":
				copied.Low = ir.NewInt(pos, 2)
			case "guard":
				branch.Cond = cond(x)
			case "return":
				early.Lhs[0] = x
			case "cleanup":
				late.SetInit(ir.Nodes{ir.NewAssignStmt(pos, x, nil)})
			case "late result":
				late.Rhs[0] = x
			case "exit":
				last.Label = pkg.Lookup("outside")
			case "alias":
				locals[1] = p
			case "unproven":
				checked.SetBounded(false)
			case "shadow":
				r.Curfn = callee
			case "hidden":
				branch.Cond.(*ir.BinaryExpr).RType = x
			}
			want := tc == "valid"
			if ok := verifiedViewInline(caller, call, inl, locals); ok != want || copied.Bounded() != want {
				t.Fatalf("verified %v, bounded %v, want both %v", ok, copied.Bounded(), want)
			}
		})
	}
}
