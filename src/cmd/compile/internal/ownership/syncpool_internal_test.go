// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Replay whole-buffer transfers against a frozen lock assignment.
// No byte, including the last one, may fall outside the guard.
func TestBufferGuards(t *testing.T) {
	initReleaseTestTypes()
	old, target := types.LocalPkg, typecheck.Target
	t.Cleanup(func() { types.LocalPkg, typecheck.Target = old, target })
	pkg := types.NewPkg("ownership.buffer", "buffer")
	types.LocalPkg = pkg
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	typ := types.NewArray(types.Types[types.TUINT8], 32768)
	types.CalcSize(typ)
	cell := ir.NewNameAt(pos, pkg.Lookup("buffer"), typ)
	cell.Class = ir.PEXTERN
	typecheck.Target.OwnershipSharedStorage.Add(cell)
	local := ir.NewNameAt(pos, pkg.Lookup("local"), typ)
	local.Class = ir.PAUTO
	mu := ir.NewNameAt(pos, pkg.Lookup("mu"), types.Types[types.TINT])
	mu.Class = ir.PEXTERN
	other := ir.NewNameAt(pos, pkg.Lookup("other"), mu.Type())
	other.Class = ir.PEXTERN

	get := ir.NewAssignStmt(pos, local, cell)
	put := ir.NewAssignStmt(pos, cell, local)
	zero := ir.NewCompLitExpr(pos, ir.OARRAYLIT, typ, nil)
	clear := ir.NewAssignStmt(pos, cell, zero)
	for _, op := range []*ir.AssignStmt{get, put, clear} {
		for _, lock := range []*ir.Name{mu, other} {
			for _, read := range []bool{false, true} {
				for _, end := range []int64{typ.Size() - 1, typ.Size()} {
					guard := ir.OwnershipGuard{Lock: mu, Hi: end}
					a := newMutexAudit(map[*ir.Name][]ir.OwnershipGuard{cell: {guard}})
					want := lock == mu && end == typ.Size() && (!read || op == get)
					if got := a.statement(lock, op, read); got != want || got && a.uses[cell] != -1 {
						t.Fatalf("%v with lock %v, read %v and end %d: accepted %v, accesses %d", op, lock, read, end, got, -a.uses[cell])
					}
				}
			}
		}
	}
	local.SetAddrtaken(true)
	if cell, _ := sharedCopy(put); cell != nil {
		t.Fatal("unverified local alias survived the transfer")
	}
	zero.List = ir.Nodes{ir.NewInt(pos, 1)}
	if cell, _ := sharedCopy(clear); cell != nil {
		t.Fatal("nonempty literal accepted as a reset")
	}
}
