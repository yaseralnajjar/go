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
	status := ir.NewFunc(pos, pos, pkg.Lookup("status"), types.NewSignature(nil, []*types.Field{
		types.NewField(pos, pkg.Lookup(".panicking"), typ),
		types.NewField(pos, pkg.Lookup("value"), typ),
	}, nil))
	recovery := map[*ir.Func]bool{handler: true, status: true}
	for _, change := range []string{"valid", "status", "optional", "optional status", "optional missing clear", "optional set", "optional wrong slot", "optional ordinary", "optional reversed", "optional missing guard", "status missing", "status wrong", "status twice", "status guarded", "status deferred", "status init", "unguarded", "handler deferred", "short-circuit", "erase", "overwrite", "uninitialized", "early return", "wrong guard", "other handler", "read pending", "active pending", "else", "still deferred", "hidden statement"} {
		t.Run(change, func(t *testing.T) {
			init := ir.NewAssignStmt(pos, pending, ir.NewBool(pos, true))
			a, b := update(), update()
			first := ir.NewAssignStmt(pos, pending, a)
			second := ir.NewAssignStmt(pos, pending, b)
			branch := ir.NewIfStmt(pos, active, ir.Nodes{second}, nil)
			guard := ir.NewIfStmt(pos, pending, ir.Nodes{call(handler)}, nil)
			group := ir.NewBlockStmt(pos, ir.Nodes{init, first, call(ordinary), branch, guard})
			report := call(status)
			report.Args = ir.Nodes{pending, active}
			switch change {
			case "optional", "optional status", "optional missing clear", "optional set", "optional wrong slot", "optional ordinary", "optional reversed", "optional missing guard":
				reset := ir.NewAssignStmt(pos, pending, ir.NewBool(pos, false))
				inner := ir.NewIfStmt(pos, pending, ir.Nodes{call(handler)}, nil)
				optional := ir.NewIfStmt(pos, active, ir.Nodes{inner, reset}, nil)
				group.List[2] = optional
				switch change {
				case "optional status":
					optional.Body[0] = report
				case "optional missing clear":
					optional.Body = optional.Body[:1]
				case "optional set":
					reset.Y = ir.NewBool(pos, true)
				case "optional wrong slot":
					reset.X = active
				case "optional ordinary":
					inner.Body[0] = call(ordinary)
				case "optional reversed":
					optional.Body[0], optional.Body[1] = reset, inner
				case "optional missing guard":
					optional.Body = ir.Nodes{call(handler)}
				}
			case "status", "status missing", "status wrong", "status twice", "status deferred", "status init":
				group.List[4] = report
				switch change {
				case "status missing":
					report.Args = nil
				case "status wrong":
					report.Args[0] = active
				case "status twice":
					report.Args[1] = pending
				case "status deferred":
					report.GoDefer = true
				case "status init":
					report.SetInit(ir.Nodes{first})
				}
			case "status guarded":
				guard.Body[0] = report
			case "unguarded":
				group.List[4] = call(handler)
			case "handler deferred":
				guard.Body[0].(*ir.CallExpr).GoDefer = true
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
			valid := plan.checkDeferred(group, nil, recovery, checked)
			want := change == "valid" || change == "status" || change == "optional" || change == "optional status"
			if valid != want {
				t.Fatalf("verified group = %v, want %v", valid, want)
			}
			if want {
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

// FuzzRecoveryCondition checks whether skipping the handler on return can
// skip an operand, a branch or a trailing statement. Each right operand
// may have side effects. Also perturb the binding of a named result.
func FuzzRecoveryCondition(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("recover.test", "recovercheck")
	pos := src.NoXPos
	for i := range 16 {
		f.Add(uint8(i), uint16(i*257), uint8(0))
		f.Add(uint8(i), uint16(0), uint8(i))
	}
	f.Fuzz(func(t *testing.T, flags uint8, ops uint16, change uint8) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("handler"), types.NewSignature(nil, nil, nil))
		x := ir.NewNameAt(pos, pkg.Lookup("r"), types.AnyType)
		x.Class, x.Curfn = ir.PAUTO, fn
		fn.Dcl = []*ir.Name{x}
		rec := ir.NewCallExpr(pos, ir.ORECOVER, nil, nil)
		as := ir.NewAssignStmt(pos, x, rec)
		x.Defn, as.Def = as, true
		as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, x)})
		op, normal := ir.ONE, false
		if flags&1 != 0 {
			op, normal = ir.OEQ, true
		}
		test := ir.NewBinaryExpr(pos, op, x, ir.NewNilExpr(pos, types.AnyType))
		if flags&2 != 0 {
			test.X, test.Y = test.Y, test.X
		}
		var cond ir.Node = test
		var eval bool
		for range flags >> 4 {
			and := ops&1 == 0
			ops >>= 1
			kind := ir.OOROR
			if and {
				kind = ir.OANDAND
			}
			if normal == and {
				eval = true
			}
			cond = ir.NewLogicalExpr(pos, kind, cond, ir.NewBool(pos, normal))
		}
		done := ir.NewReturnStmt(pos, nil)
		guard := ir.NewIfStmt(pos, cond, ir.Nodes{done}, nil)
		fn.Body = ir.Nodes{guard}
		if flags&4 != 0 {
			guard.SetInit(ir.Nodes{as})
		} else {
			fn.Body = ir.Nodes{as, guard}
		}
		if flags&8 != 0 {
			guard.Else = ir.Nodes{done}
		}
		if ops&1 != 0 {
			fn.Body.Append(done)
		}
		want := eval || normal || len(guard.Else) != 0 || ops&1 != 0
		switch change % 8 {
		case 1:
			x.SetAddrtaken(true)
		case 2:
			as.Def = false
		case 3:
			guard.Body.Append(ir.NewReturnStmt(pos, ir.Nodes{x}))
		case 4:
			x.Curfn = nil
		case 5:
			rec.SetInit(ir.Nodes{done})
		case 6:
			test.SetInit(ir.Nodes{done})
		case 7:
			as.SetInit(nil)
		}
		slot, report := recoveryCondition(fn)
		if change%8 != 0 {
			if slot != nil {
				t.Fatal("eliminated invalid binding")
			}
			return
		}
		if slot == nil || *slot != test || report != want || len(fn.Dcl) != 0 || len(guard.Init()) != 0 || fn.Body[0] != guard {
			t.Fatalf("comparison found %t, normal path %t, want %t", slot != nil, report, want)
		}
	})
}

// Vary the number of registrations and the location of a damaged
// instruction independently. Forwarding is sound only when skipped
// handlers preserve the input bit and the failure result is exact.
func FuzzForwardedRecovery(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.recovery", "recovery")
	bit := types.Types[types.TBOOL]
	word := types.Types[types.TINT]
	fn := ir.NewFunc(pos, pos, pkg.Lookup("forward"), types.NewSignature(nil, nil, []*types.Field{
		types.NewField(pos, nil, word), types.NewField(pos, nil, bit),
	}))
	handler := ir.NewFunc(pos, pos, pkg.Lookup("catch"), types.NewSignature(nil, nil, nil))
	recovery := map[*ir.Func]bool{handler: true}
	plan := unwindPlan{fn: fn.Nname}
	temp := func(i int) *ir.Name {
		x := ir.NewNameAt(pos, pkg.LookupNum("flag", i), bit)
		x.Curfn, x.Class = fn, ir.PAUTO
		x.SetAutoTemp(true)
		return x
	}
	for i := range 18 {
		f.Add(uint8(3), uint8(1), uint8(i))
	}
	f.Fuzz(func(t *testing.T, count, at, change uint8) {
		n := 1 + int(count%16)
		slot := int(at) % n
		op := change % 18
		pending := temp(0)
		init := ir.NewAssignStmt(pos, pending, ir.NewBool(pos, true))
		body := ir.Nodes{init}
		for i := range n {
			active := temp(i + 1)
			invoke := ir.NewCallExpr(pos, ir.OCALLFUNC, handler.Nname, nil)
			guard := ir.NewIfStmt(pos, pending, ir.Nodes{invoke}, nil)
			clear := ir.NewAssignStmt(pos, pending, ir.NewBool(pos, false))
			outer := ir.NewIfStmt(pos, active, ir.Nodes{guard, clear}, nil)
			if i == slot {
				switch op {
				case 1:
					outer.Cond = pending
				case 2:
					active.SetAddrtaken(true)
				case 3:
					guard.Cond = active
				case 4:
					invoke.GoDefer = true
				case 5:
					clear.X = active
				case 6:
					clear.Y = ir.NewBool(pos, true)
				case 7:
					outer.Body = ir.Nodes{clear, guard}
				case 8:
					outer.Else = ir.Nodes{clear}
				case 9:
					outer.Body = ir.Nodes{invoke, clear}
				}
			}
			body = append(body, outer)
		}
		ret := ir.NewReturnStmt(pos, ir.Nodes{ir.NewZero(pos, word), ir.NewBool(pos, true)})
		ret.Results[1].SetType(bit)
		forward := ir.NewIfStmt(pos, pending, ir.Nodes{ret}, nil)
		switch op {
		case 10:
			init.Y = ir.NewBool(pos, false)
		case 11:
			pending.Curfn = handler
		case 12:
			ret.Results[0] = ir.NewOne(pos, word)
		case 13:
			ret.Results[1] = ir.NewBool(pos, false)
		case 14:
			ret.Results = ret.Results[1:]
		case 15:
			forward.Cond = temp(n + 1)
		case 16:
			forward.Body = ir.Nodes{init, ret}
		case 17:
			forward.Body = ir.Nodes{ret, ret}
		}
		group := ir.NewBlockStmt(pos, append(body, forward))
		if got := plan.checkDeferred(group, fn, recovery, nil); got != (op == 0) {
			t.Fatalf("verified %v for operation %d at %d of %d", got, op, slot, n)
		}
	})
}

// A handler must not run for a failure evaluating its own arguments.
// Mix immediate slots with operands that require evaluation, and vary
// the declaration and exact type of each slot independently.
func FuzzRecoveryArguments(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.recoveryargs", "recoveryargs")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
	integer := types.Types[types.TINT]
	ptr := types.NewPtr(integer)
	kinds := []*types.Type{ptr, types.NewSlice(integer), types.NewMap(integer, integer), types.NewPtr(ptr), types.NewSlice(ptr), types.NewMap(integer, ptr)}
	for k := range kinds {
		for flag := range 8 {
			f.Add([]byte{byte(k), byte(flag)})
		}
	}
	f.Add([]byte{0, 0, 1, 1, 2, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64 {
			return
		}
		var args ir.Nodes
		var fields []*types.Field
		want := true
		for len(data) >= 2 {
			kind, flags := int(data[0])%len(kinds), data[1]
			data = data[2:]
			typ := kinds[kind]
			x := ir.NewNameAt(pos, pkg.Lookup("slot"), typ)
			x.Curfn = fn
			x.Class = []ir.Class{ir.PAUTO, ir.PPARAM, ir.PPARAMOUT, ir.PEXTERN}[flags&3]
			x.SetAutoTemp(flags&4 != 0)
			x.SetIsClosureVar(flags&8 != 0)
			x.SetAddrtaken(flags&16 != 0)
			if flags&32 != 0 {
				x.Curfn = nil
			}
			var arg ir.Node = x
			if flags&64 != 0 {
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
				call.SetType(typ)
				arg = call
			}
			if flags&128 != 0 {
				typ = integer
			}
			fields = append(fields, types.NewField(pos, nil, typ))
			args = append(args, arg)
			want = want && kind < 3 && flags <= 1
		}
		sig := types.NewSignature(nil, fields, nil)
		if recoveryArguments(fn, sig, args) != want {
			t.Fatalf("argument list %v: want accepted = %t", args, want)
		}
	})
}
