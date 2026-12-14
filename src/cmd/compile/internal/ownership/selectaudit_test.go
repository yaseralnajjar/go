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

// Keep all types correct while changing one part of the transfer.
func TestSelectPointerAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("select.audit", "audit")
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("main"), sig)
	ptr := types.NewPtr(types.Types[types.TUINT8])
	name := func(s string, typ *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(s), typ)
		x.Class, x.Curfn = ir.PAUTO, fn
		return x
	}
	channel := types.NewChan(ptr, types.Cboth)
	a, b := name("a", channel), name("b", channel)
	p, q := name("p", ptr), name("q", ptr)
	cancelled := name("cancelled", types.Types[types.TBOOL])
	address := func(x ir.Node) ir.Node { return ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], x) }
	call := func(s string, args ...ir.Node) *ir.CallExpr {
		f := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(s), sig)
		return ir.NewCallExpr(pos, ir.OCALLFUNC, f.Nname, args)
	}
	reg := call("ownershipRegister", address(a), ir.NewInt(pos, 3), ir.NewBool(pos, true), ir.NewInt(pos, 0), address(p))
	if !registeredPointer(reg, a, p, 3, true) || registeredPointer(reg, b, p, 3, true) || registeredPointer(reg, a, q, 3, true) || registeredPointer(reg, a, p, 4, true) || registeredPointer(reg, a, p, 3, false) {
		t.Fatal("registration must identify the exact transfer")
	}
	exchange := call("ownershipExchangePointer", address(a), p, ir.NewBool(pos, true))
	as := ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{p, cancelled}, ir.Nodes{exchange})
	drop := call("ownershipFree", p, ir.NewUintptr(pos, 1))
	test := ir.NewBinaryExpr(pos, ir.ONE, p, ir.NewNilExpr(pos, ptr))
	guard := ir.NewIfStmt(pos, test, ir.Nodes{drop}, nil)
	ret := ir.NewReturnStmt(pos, nil)
	for _, tc := range []struct {
		name    string
		cleanup ir.Nodes
		want    bool
	}{
		{"guarded", ir.Nodes{guard, ret}, true},
		{"missing", ir.Nodes{ret}, false},
		{"unconditional", ir.Nodes{drop, ret}, false},
		{"duplicate", ir.Nodes{guard, guard, ret}, false},
		{"extra", ir.Nodes{guard, drop, ret}, false},
		{"fallthrough", ir.Nodes{guard}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stop := ir.NewIfStmt(pos, cancelled, tc.cleanup, nil)
			body := ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{as, stop})}
			if selectedPointer(body, a, p, p, true) != tc.want || selectedPointer(body, b, p, p, true) || selectedPointer(body, a, p, q, true) || selectedPointer(body, a, p, p, false) {
				t.Fatal("incorrect exchange or cancellation proof")
			}
		})
	}

	exchange = call("ownershipExchangePointer", address(a), ir.NewNilExpr(pos, ptr), ir.NewBool(pos, false))
	as = ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{q, cancelled}, ir.Nodes{exchange})
	newDrop := call("ownershipFree", q, ir.NewUintptr(pos, 1))
	newGuard := ir.NewIfStmt(pos, ir.NewBinaryExpr(pos, ir.ONE, q, ir.NewNilExpr(pos, ptr)), ir.Nodes{newDrop}, nil)
	commit := ir.NewAssignStmt(pos, p, q)
	for _, tc := range []struct {
		name          string
		cleanup       ir.Nodes
		retire, store ir.Node
		want          bool
	}{
		{"refill", ir.Nodes{newGuard, guard, ret}, guard, commit, true},
		{"leak old", ir.Nodes{newGuard, ret}, guard, commit, false},
		{"leak incoming", ir.Nodes{guard, ret}, guard, commit, false},
		{"twice", ir.Nodes{newGuard, guard, guard, ret}, guard, commit, false},
		{"retire incoming", ir.Nodes{newGuard, guard, ret}, newGuard, commit, false},
		{"unconditional retire", ir.Nodes{newGuard, guard, ret}, drop, commit, false},
		{"reverse", ir.Nodes{newGuard, guard, ret}, guard, ir.NewAssignStmt(pos, q, p), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stop := ir.NewIfStmt(pos, cancelled, tc.cleanup, nil)
			body := ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{as, stop}), tc.retire, tc.store}
			if verifiedRefill(body, a, p, q) != tc.want || verifiedRefill(body, a, p, p) || verifiedRefill(body, b, p, q) {
				t.Fatal("incorrect refill proof")
			}
		})
	}
}
