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
	call.Reshape = true
	accept(false)
	call.Reshape = false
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

// With all boolean results a guard on the wrong slot remains well
// typed. Check the whole sequence including discarded output slots.
func FuzzResultGuard(f *testing.F) {
	initReleaseTestTypes()
	f.Add(uint8(1), uint8(2), uint8(0), uint8(1), uint8(0))
	f.Add(uint8(1), uint8(1), uint8(0), uint8(1), uint8(1))
	f.Add(uint8(7), uint8(8), uint8(2), uint8(3), uint8(4))
	pos := src.NoXPos
	pkg := types.NewPkg("guard.test", "guard")
	b := types.Types[types.TBOOL]
	f.Fuzz(func(t *testing.T, width, test, i, j, mutation uint8) {
		n := 2 + int(width%16)
		outputs := make([]*types.Field, n)
		slots := make(ir.Nodes, n)
		for k := range outputs {
			outputs[k] = types.NewField(pos, nil, b)
			v := ir.NewNameAt(pos, pkg.LookupNum("slot", k), b)
			v.SetAutoTemp(true)
			v.Class = ir.PAUTO
			slots[k] = v
		}
		sig := types.NewSignature(nil, nil, outputs)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("produce"), sig)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		call.SetType(sig.ResultsTuple())
		signals := unwindPlan{fn: call}
		as := ir.NewAssignListStmt(pos, ir.OAS2FUNC, slots, ir.Nodes{call})
		exit := ir.NewReturnStmt(pos, nil)
		cond := int(test) % n
		g := ir.NewIfStmt(pos, slots[cond], ir.Nodes{exit}, nil)
		block := ir.NewBlockStmt(pos, ir.Nodes{as, g})
		a, b := int(i)%n, int(j)%n
		want := cond == n-1
		switch mutation % 9 {
		case 0: // unchanged
		case 1: // alias two stores
			slots[a] = slots[b]
			want = want && a == b
		case 2: // use the result on failure
			g.Body = ir.Nodes{ir.NewAssignStmt(pos, ir.BlankNode, slots[a]), exit}
			want = false
		case 3: // omit a slot
			as.Lhs = slots[:n-1]
			want = false
		case 4: // swap the guard variable with another result
			slots[a], slots[b] = slots[b], slots[a]
			want = slots[n-1] == g.Cond
		case 5:
			slots[a].(*ir.Name).SetAddrtaken(true)
			want = false
		case 6:
			call.GoDefer = true
			want = false
		case 7:
			g.Body = nil
			want = false
		case 8: // apply a single-result reshape to a tuple
			call.Reshape = true
			want = false
		}
		if got := signals.checkedValue(block) != nil; got != want {
			t.Fatalf("accepted=%v, want %v for %d slots, test %d, change %d at %d,%d", got, want, n, cond, mutation%9, a, b)
		}
	})
}

// Two strings and a bool have the right representation but do not
// establish the checked error contract. Require the producer's effects
// and an immediate exit that cannot read any staged slot.
func TestErrorGuardAudit(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("guard.error", "guard")
	var results []*types.Field
	var slots ir.Nodes
	for i, kind := range []types.Kind{types.TBOOL, types.TSTRING, types.TSTRING, types.TBOOL} {
		typ := types.Types[kind]
		results = append(results, types.NewField(pos, nil, typ))
		x := ir.NewNameAt(pos, pkg.LookupNum("slot", i), typ)
		x.SetAutoTemp(true)
		x.Class = ir.PAUTO
		slots.Append(x)
	}
	sig := types.NewSignature(nil, nil, results)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Read"), sig)
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	call.SetType(sig.ResultsTuple())
	assign := ir.NewAssignListStmt(pos, ir.OAS2FUNC, slots, ir.Nodes{call})
	exit := ir.NewReturnStmt(pos, nil)
	guard := ir.NewIfStmt(pos, slots[3], ir.Nodes{exit}, nil)
	block := ir.NewBlockStmt(pos, ir.Nodes{assign, guard})
	signals := unwindPlan{fn: call}
	accept := func(want bool) {
		t.Helper()
		if got := signals.checkedValue(block) == assign; got != want {
			t.Fatalf("error guard accepted = %t, want %t", got, want)
		}
	}
	accept(false)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ErrorResult: true})
	accept(false)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ErrorResult: true, Unwinds: true})
	accept(true)
	guard.Cond = slots[0]
	accept(false)
	guard.Cond = slots[3]
	for _, slot := range slots {
		guard.Body = ir.Nodes{ir.NewAssignStmt(pos, ir.BlankNode, slot), exit}
		accept(false)
	}
	guard.Body = ir.Nodes{exit}
	assign.Lhs[1] = slots[2]
	accept(false)
}
