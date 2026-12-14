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
			if selectedPointer(body, a, p, p, nil, true) != tc.want || selectedPointer(body, b, p, p, nil, true) || selectedPointer(body, a, p, q, nil, true) || selectedPointer(body, a, p, p, nil, false) {
				t.Fatal("incorrect exchange or cancellation proof")
			}
		})
	}

	status := name("ok", types.Types[types.TBOOL])
	for _, tc := range []struct {
		name  string
		value ir.Node
		want  bool
	}{
		{"selected pair", test, true},
		{"wrong slot", ir.NewBinaryExpr(pos, ir.ONE, q, ir.NewNilExpr(pos, ptr)), false},
		{"inverted status", ir.NewBinaryExpr(pos, ir.OEQ, p, ir.NewNilExpr(pos, ptr)), false},
		{"fabricated status", ir.NewBool(pos, true), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			take := call("ownershipDrainPointer", address(a))
			receive := ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{p, cancelled}, ir.Nodes{take})
			stop := ir.NewIfStmt(pos, cancelled, ir.Nodes{guard, ret}, nil)
			ready := ir.NewAssignStmt(pos, status, tc.value)
			ready.Def = true
			status.Defn = ready
			body := ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{receive, stop, ready})}
			if selectedPointer(body, a, p, p, status, false) != tc.want || selectedPointer(body, b, p, p, status, false) || selectedPointer(body, a, p, p, nil, false) || selectedPointer(body, a, p, p, cancelled, false) {
				t.Fatal("incorrect proof of selected status")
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

	// A selected store must use the registered channel, the same index
	// and the received slot. The failure path must still own the slot.
	q.SetAutoTemp(true)
	dst := name("dst", types.NewSlice(ptr))
	other := name("other", dst.Type())
	i := name("i", types.Types[types.TINT])
	j := name("j", types.Types[types.TINT])
	idx := ir.NewIndexExpr(pos, dst, i)
	stop := ir.NewIfStmt(pos, cancelled, ir.Nodes{newGuard, ret}, nil)
	fetch := ir.NewBlockStmt(pos, ir.Nodes{as, stop})
	wide := func(x ir.Node) ir.Node { return ir.NewConvExpr(pos, ir.OCONV, types.Types[types.TUINT64], x) }
	check := func(root, index ir.Node, drop ir.Node) ir.Node {
		test := ir.NewBinaryExpr(pos, ir.OGE, wide(index), wide(ir.NewUnaryExpr(pos, ir.OLEN, root)))
		return ir.NewIfStmt(pos, test, ir.Nodes{drop, ret}, nil)
	}
	bounds := check(dst, i, newGuard)
	for _, tc := range []struct {
		name                        string
		target, index, clear, check ir.Node
		want                        bool
	}{
		{"indexed", dst, i, q, bounds, true},
		{"different target", other, i, q, bounds, false},
		{"different index", dst, j, q, bounds, false},
		{"wrong clear", dst, i, p, bounds, false},
		{"different bound", dst, i, q, check(other, i, newGuard), false},
		{"different checked index", dst, i, q, check(dst, j, newGuard), false},
		{"wrong rollback", dst, i, q, check(dst, i, guard), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := call("ownershipReplacePointer", tc.target, tc.index, q, ir.NewUintptr(pos, 1))
			clear := ir.NewAssignStmt(pos, tc.clear, ir.NewNilExpr(pos, ptr))
			body := ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{fetch, tc.check, ir.NewBlockStmt(pos, ir.Nodes{store, clear})})}
			slot, operations := selectedStore(body, idx)
			if valid := slot == q && selectedPointer(operations, a, q, slot, nil, false); valid != tc.want {
				t.Fatalf("valid=%v, want %v", valid, tc.want)
			}
		})
	}
}

// A discarded receive has no user-visible pointer to audit later. Change
// one instruction in its short transfer sequence at a time.
func TestDiscardPointerAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("discard.audit", "audit")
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
	slot, other := name("slot", ptr), name("other", ptr)
	slot.SetAutoTemp(true)
	cancelled := name("cancelled", types.Types[types.TBOOL])
	cancelled.SetAutoTemp(true)
	status := name("status", types.Types[types.TBOOL])
	call := func(s string, args ...ir.Node) *ir.CallExpr {
		f := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(s), sig)
		return ir.NewCallExpr(pos, ir.OCALLFUNC, f.Nname, args)
	}
	handle := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], a)
	recv := call("ownershipDrainPointer", handle)
	as := ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{slot, cancelled}, ir.Nodes{recv})
	drop := call("ownershipFree", slot, ir.NewUintptr(pos, 1))
	full := ir.NewBinaryExpr(pos, ir.ONE, slot, ir.NewNilExpr(pos, ptr))
	empty := ir.NewBinaryExpr(pos, ir.OEQ, slot, ir.NewNilExpr(pos, ptr))
	guard := ir.NewIfStmt(pos, full, ir.Nodes{drop}, nil)
	ret := ir.NewReturnStmt(pos, nil)
	stop := ir.NewIfStmt(pos, cancelled, ir.Nodes{guard, ret}, nil)
	br := ir.NewBranchStmt(pos, ir.OBREAK, nil)
	done := ir.NewIfStmt(pos, empty, ir.Nodes{br}, nil)
	ready := ir.NewAssignStmt(pos, status, full)
	for _, tc := range []struct {
		name   string
		body   ir.Nodes
		drain  bool
		status *ir.Name
		want   bool
	}{
		{"receive", ir.Nodes{as, stop, guard}, false, nil, true},
		{"range", ir.Nodes{as, stop, done, guard}, true, nil, true},
		{"status", ir.Nodes{as, stop, ready, guard}, false, status, true},
		{"wrong status", ir.Nodes{as, stop, ir.NewAssignStmt(pos, status, empty), guard}, false, status, false},
		{"no status", ir.Nodes{as, stop, guard}, false, status, false},
		{"no exit", ir.Nodes{as, stop, guard}, true, nil, false},
		{"wrong exit", ir.Nodes{as, stop, ir.NewIfStmt(pos, full, ir.Nodes{br}, nil), guard}, true, nil, false},
		{"continue", ir.Nodes{as, stop, ir.NewIfStmt(pos, empty, ir.Nodes{ir.NewBranchStmt(pos, ir.OCONTINUE, nil)}, nil), guard}, true, nil, false},
		{"unconditional", ir.Nodes{as, stop, drop}, false, nil, false},
		{"repeat", ir.Nodes{as, stop, guard, guard}, false, nil, false},
		{"missing", ir.Nodes{as, stop}, false, nil, false},
		{"change slot", ir.Nodes{as, stop, ir.NewAssignStmt(pos, slot, other), guard}, false, nil, false},
		{"no rollback", ir.Nodes{as, ir.NewIfStmt(pos, cancelled, ir.Nodes{ret}, nil), guard}, false, nil, false},
		{"duplicate rollback", ir.Nodes{as, ir.NewIfStmt(pos, cancelled, ir.Nodes{guard, guard, ret}, nil), guard}, false, nil, false},
		{"wrong flag", ir.Nodes{as, ir.NewIfStmt(pos, status, ir.Nodes{guard, ret}, nil), guard}, false, nil, false},
		{"fallthrough", ir.Nodes{as, ir.NewIfStmt(pos, cancelled, ir.Nodes{guard}, nil), guard}, false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := ir.NewBlockStmt(pos, tc.body)
			if (discardedPointer(block, a, tc.drain, tc.status) == slot) != tc.want || discardedPointer(block, b, tc.drain, tc.status) != nil {
				t.Fatal("incorrect discard or rollback proof")
			}
		})
	}
}
