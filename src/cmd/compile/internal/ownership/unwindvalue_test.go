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

// Use two booleans so a swapped condition cannot be detected by type.
func TestValueGuardAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("value.test", "value")
	b := types.Types[types.TBOOL]
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, b), types.NewField(pos, nil, b)})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("test"), sig)
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	call.SetType(sig.ResultsTuple())
	signals := unwindPlan{fn: call}
	tmp := func(sym string) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(sym), b)
		x.SetAutoTemp(true)
		x.Class = ir.PAUTO
		return x
	}
	value, failed := tmp("value"), tmp("failed")
	assign := ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{value, failed}, ir.Nodes{call})
	exit := ir.NewReturnStmt(pos, nil)
	guard := ir.NewIfStmt(pos, failed, ir.Nodes{exit}, nil)
	block := ir.NewBlockStmt(pos, ir.Nodes{assign, guard})
	accept := func(want bool) {
		t.Helper()
		if got := signals.checkedValue(block) == assign; got != want {
			t.Fatalf("guard accepted = %t, want %t", got, want)
		}
	}
	accept(true)
	guard.Cond = value
	accept(false)
	guard.Cond = failed
	guard.Body = nil
	accept(false)
	guard.Body = ir.Nodes{ir.NewAssignStmt(pos, ir.BlankNode, value), exit}
	accept(false)
	guard.Body = ir.Nodes{exit}
	value.SetAddrtaken(true)
	accept(false)
	value.SetAddrtaken(false)
	assign.Lhs[0] = failed
	accept(false)
	assign.Lhs[0] = value
	accept(true)
	delete(signals, fn)
	accept(false)
}
