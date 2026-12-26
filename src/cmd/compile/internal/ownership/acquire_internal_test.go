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

// A rollback can inspect a different owner even when it has exactly
// the same type as the failed result. Vary the path to that operand
// independently of the guard so hidden references are checked too.
func FuzzAcquisitionGuard(f *testing.F) {
	initReleaseTestTypes()
	for i := range 14 {
		f.Add(uint8(i), uint8(i), uint8(0))
	}
	f.Add(uint8(0), uint8(2), uint8(1))
	f.Add(uint8(0), uint8(3), uint8(1))
	pos := src.NoXPos
	pkg := types.NewPkg("guard.test", "guard")
	ptr := types.NewPtr(types.Types[types.TINT64])
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, ptr)})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("acquire"), sig)
	cleanup := ir.NewFunc(pos, pos, pkg.Lookup("cleanup"), types.NewSignature(nil, nil, nil))
	f.Fuzz(func(t *testing.T, mutation, path, which uint8) {
		newSlot := func(name string) *ir.Name {
			n := ir.NewNameAt(pos, pkg.Lookup(name), ptr)
			n.SetAutoTemp(true)
			n.Class = ir.PAUTO
			return n
		}
		slot, prev := newSlot("result"), newSlot("previous")
		arg := prev
		if which&1 != 0 {
			arg = slot
		}
		drop := ir.NewCallExpr(pos, ir.OCALLFUNC, cleanup.Nname, nil)
		switch path % 4 {
		case 0:
			drop.Args = ir.Nodes{arg}
		case 1:
			drop.KeepAlive = []*ir.Name{arg}
		case 2:
			drop.RType = arg
		case 3:
			drop.DeferAt = arg
		}
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		call.SetType(ptr)
		as := ir.NewAssignStmt(pos, slot, call)
		cond := ir.NewBinaryExpr(pos, ir.OEQ, slot, ir.NewNilExpr(pos, ptr))
		exit := ir.NewReturnStmt(pos, nil)
		guard := ir.NewIfStmt(pos, cond, ir.Nodes{drop, exit}, nil)
		block := ir.NewBlockStmt(pos, ir.Nodes{as, guard})
		switch mutation % 14 {
		case 1:
			cond.X = prev
		case 2:
			cond.SetOp(ir.ONE)
		case 3:
			cond.Y = prev
		case 4:
			guard.Body = guard.Body[:1]
		case 5:
			guard.Else = ir.Nodes{exit}
		case 6:
			guard.PtrInit().Append(drop)
		case 7:
			call.GoDefer = true
		case 8:
			call.SetType(types.Types[types.TINT64])
		case 9:
			slot.Class = ir.PPARAM
		case 10:
			slot.SetAutoTemp(false)
		case 11:
			block.List = append(block.List, exit)
		case 12:
			block.PtrInit().Append(drop)
		case 13:
			cond.Y.(*ir.NilExpr).PtrInit().Append(drop)
		}
		want := mutation%14 == 0 && which&1 == 0
		if got := checkedAcquisition(block); got != want {
			t.Fatalf("mutation %d path %d slot %d: accepted=%v, want %v", mutation, path, which, got, want)
		}
	})
}
