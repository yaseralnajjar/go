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

func TestDeferredFailureAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	typ := types.Types[types.TBOOL]
	pkg := types.NewPkg("defer.test", "defercheck")
	temp := func(name string) *ir.Name {
		n := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		n.Class = ir.PAUTO
		n.SetAutoTemp(true)
		return n
	}
	pending, active := temp("pending"), temp("active")
	helper := ir.NewFunc(pos, pos, pkg.Lookup("helper"), types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, typ)}))
	handler := ir.NewFunc(pos, pos, pkg.Lookup("handler"), types.NewSignature(nil, nil, nil))
	ordinary := ir.NewFunc(pos, pos, pkg.Lookup("ordinary"), handler.Type())
	call := func(fn *ir.Func) *ir.CallExpr {
		return ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	}
	update := func() *ir.LogicalExpr {
		invoke := call(helper)
		invoke.SetType(typ)
		return ir.NewLogicalExpr(pos, ir.OOROR, invoke, pending)
	}
	plan := unwindPlan{helper: helper.Nname}
	recovery := map[*ir.Func]bool{handler: true}
	for _, change := range []string{"valid", "short-circuit", "erase", "overwrite", "uninitialized", "early return", "wrong guard", "other handler", "read pending", "active pending", "else", "still deferred", "hidden statement"} {
		t.Run(change, func(t *testing.T) {
			init := ir.NewAssignStmt(pos, pending, ir.NewBool(pos, true))
			a, b := update(), update()
			first := ir.NewAssignStmt(pos, pending, a)
			second := ir.NewAssignStmt(pos, pending, b)
			branch := ir.NewIfStmt(pos, active, ir.Nodes{second}, nil)
			guard := ir.NewIfStmt(pos, pending, ir.Nodes{call(handler)}, nil)
			group := ir.NewBlockStmt(pos, ir.Nodes{init, first, call(ordinary), branch, guard})
			switch change {
			case "short-circuit":
				b.X, b.Y = b.Y, b.X
			case "erase":
				b.Y = ir.NewBool(pos, false)
			case "overwrite":
				second.X = active
			case "uninitialized":
				init.X = active
			case "early return":
				group.List[2] = ir.NewReturnStmt(pos, nil)
			case "wrong guard":
				guard.Cond = active
			case "other handler":
				guard.Body[0] = call(ordinary)
			case "read pending":
				group.List[2].(*ir.CallExpr).Args = ir.Nodes{pending}
			case "active pending":
				branch.Cond = pending
			case "else":
				branch.Else = ir.Nodes{first}
			case "still deferred":
				b.X.(*ir.CallExpr).GoDefer = true
			case "hidden statement":
				b.SetInit(ir.Nodes{ir.NewReturnStmt(pos, nil)})
			}
			checked := make(map[*ir.LogicalExpr]bool)
			plan.checkDeferred(group, recovery, checked)
			if change == "valid" {
				if !checked[a] || !checked[b] {
					t.Fatal("missing checked update")
				}
			} else if len(checked) != 0 {
				t.Fatal("admitted an update in a malformed defer group")
			}
		})
	}
}

func TestDeferredDrainAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("drain.test", "drain")
	flag := types.Types[types.TBOOL]
	mask := types.Types[types.TUINT8]
	result := []*types.Field{types.NewField(pos, nil, flag)}
	helper := ir.NewFunc(pos, pos, pkg.Lookup("fail"), types.NewSignature(nil, nil, result))
	slot := types.NewField(pos, pkg.Lookup("slot"), mask)
	other := types.NewField(pos, pkg.Lookup("other"), mask)
	record := types.NewPtr(types.NewStruct([]*types.Field{slot, other}))
	drain := ir.NewFunc(pos, pos, pkg.Lookup("drain"), types.NewSignature(nil, []*types.Field{types.NewField(pos, pkg.Lookup("frame"), record)}, result))
	drain.DeclareParams(true)
	frame := drain.Dcl[0]
	temp := func(s string, typ *types.Type) *ir.Name {
		v := ir.NewNameAt(pos, pkg.Lookup(s), typ)
		v.Class, v.Curfn = ir.PAUTO, drain
		v.SetAutoTemp(true)
		return v
	}
	key, index := temp("key", types.Types[types.TINT]), temp("index", types.Types[types.TINT])
	pending := temp("pending", flag)
	field := func(f *types.Field) *ir.SelectorExpr {
		x := ir.NewSelectorExpr(pos, ir.ODOTPTR, frame, f.Sym)
		x.SetType(mask)
		x.Selection = f
		return x
	}
	bit := func(i ir.Node) ir.Node {
		one := ir.NewInt(pos, 1)
		one.SetType(mask)
		return ir.NewBinaryExpr(pos, ir.OLSH, one, ir.NewConvExpr(pos, ir.OCONV, types.Types[types.TUINT], i))
	}
	srcLoop := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 4), nil, false)
	plan := unwindPlan{helper: helper.Nname, drain: srcLoop}
	for _, change := range []string{"valid", "clear slot", "clear bit", "wrong step", "wrong length", "missing update", "other return", "seed", "clear late", "repeat"} {
		t.Run(change, func(t *testing.T) {
			seed := ir.NewAssignStmt(pos, pending, ir.NewBool(pos, false))
			step := ir.NewAssignStmt(pos, index, ir.NewBinaryExpr(pos, ir.OSUB, ir.NewInt(pos, 3), key))
			armed := ir.NewBinaryExpr(pos, ir.ONE, ir.NewBinaryExpr(pos, ir.OAND, field(slot), bit(index)), ir.NewInt(pos, 0))
			clear := ir.NewAssignOpStmt(pos, ir.OANDNOT, field(slot), bit(index))
			invoke := ir.NewCallExpr(pos, ir.OCALLFUNC, helper.Nname, nil)
			invoke.SetType(flag)
			update := ir.NewLogicalExpr(pos, ir.OOROR, invoke, pending)
			save := ir.NewAssignStmt(pos, pending, update)
			arm := ir.NewIfStmt(pos, armed, ir.Nodes{clear, save}, nil)
			loop := ir.NewRangeStmt(pos, key, nil, ir.NewInt(pos, 4), ir.Nodes{step, arm}, false)
			ret := ir.NewReturnStmt(pos, ir.Nodes{pending})
			drain.Body = ir.Nodes{seed, loop, ret}
			switch change {
			case "clear slot":
				clear.X = field(other)
			case "clear bit":
				clear.Y = bit(key)
			case "wrong step":
				step.Y = key
			case "wrong length":
				loop.X = ir.NewInt(pos, 3)
			case "missing update":
				arm.Body[1] = invoke
			case "other return":
				ret.Results[0] = ir.NewBool(pos, false)
			case "seed":
				seed.Y = ir.NewBool(pos, true)
			case "clear late":
				arm.Body = ir.Nodes{save, clear}
			case "repeat":
				loop.Body.Append(arm)
			}
			checked := make(map[*ir.LogicalExpr]bool)
			got := plan.checkDrain(drain, srcLoop, checked)
			if got != (change == "valid") || checked[update] != got {
				t.Fatalf("drain accepted=%t, update checked=%t", got, checked[update])
			}
		})
	}
}
