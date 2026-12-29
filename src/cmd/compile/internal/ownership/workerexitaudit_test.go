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

func TestWorkerExitAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("exit.test", "exittest")
	flag := types.Types[types.TBOOL]
	void := types.NewSignature(nil, nil, nil)
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, flag)})
	root := ir.NewFunc(pos, pos, pkg.Lookup("task"), void)
	middle := ir.NewFunc(pos, pos, pkg.Lookup("middle"), sig)
	leaf := ir.NewFunc(pos, pos, pkg.Lookup("leaf"), sig)
	exit := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("Goexit"), void)
	ret := func(v bool) *ir.ReturnStmt { return ir.NewReturnStmt(pos, ir.Nodes{ir.NewBool(pos, v)}) }
	call := func(fn *ir.Func) *ir.CallExpr {
		x := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		x.SetType(flag)
		return x
	}
	helpers := map[*ir.Func]bool{middle: true, leaf: true}
	for _, change := range []string{"valid", "lost site", "duplicate site", "ignored", "inverted", "wrong caller", "wrong callee", "non-exit", "ordinary exit", "hidden call", "runtime reference", "deferred", "else", "missing arm", "entry result", "other consumer"} {
		t.Run(change, func(t *testing.T) {
			a, b := call(middle), call(leaf)
			stop := ret(true)
			upper := ir.NewIfStmt(pos, a, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil)
			lower := ir.NewIfStmt(pos, b, ir.Nodes{ret(true)}, nil)
			root.Body = ir.Nodes{upper}
			middle.Body = ir.Nodes{lower, ret(false)}
			leaf.Body = ir.Nodes{stop}
			proof := exitProof{upper: {root, a}, lower: {middle, b}, stop: {leaf, call(exit)}}
			switch change {
			case "lost site":
				leaf.Body = nil
			case "duplicate site":
				middle.Body.Append(lower)
			case "ignored":
				root.Body[0] = a
			case "inverted":
				lower.Cond = ir.NewUnaryExpr(pos, ir.ONOT, b)
			case "wrong caller":
				root.Body, middle.Body = middle.Body, root.Body
			case "wrong callee":
				upper.Cond = call(leaf)
			case "non-exit":
				stop.Results[0] = ir.NewBool(pos, false)
			case "ordinary exit":
				middle.Body[1] = ret(true)
			case "hidden call":
				lower.SetInit(ir.Nodes{call(leaf)})
			case "runtime reference":
				root.Body.Append(call(exit))
			case "deferred":
				b.GoDefer = true
			case "else":
				upper.Else = ir.Nodes{ir.NewReturnStmt(pos, nil)}
			case "missing arm":
				lower.Body = nil
			case "entry result":
				upper.Body[0] = ret(true)
			case "other consumer":
				root.Body.Append(call(middle))
			}
			if got := proof.verify([]*ir.Func{root, middle, leaf}, helpers); got != (change == "valid") {
				t.Fatalf("exit proof accepted=%t", got)
			}
		})
	}
}

func TestCancellationProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("timer.audit", "timer")
	flag := types.Types[types.TBOOL]
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, flag)})
	main := ir.NewFunc(pos, pos, pkg.Lookup("main"), types.NewSignature(nil, nil, nil))
	helper := ir.NewFunc(pos, pos, pkg.Lookup("pause"), sig)
	duration := types.Types[types.TINT64]
	deadline := types.Types[types.TUINT64]
	params := []*types.Field{types.NewField(pos, nil, duration), types.NewField(pos, nil, deadline)}
	sleep := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSleep"), types.NewSignature(nil, params, sig.Results()))
	other := ir.NewFunc(pos, pos, pkg.Lookup("other"), sig)
	helpers := map[*ir.Func]bool{helper: true}
	call := func(fn *ir.Func) *ir.CallExpr {
		x := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		x.SetType(flag)
		return x
	}
	for _, change := range []string{"valid", "lost guard", "unconditional", "ignored result", "swapped", "reversed", "normal return", "deferred", "duplicate", "inserted call", "hidden", "entry value", "changed target", "else arm", "outside guard", "removed cleanup", "missing duration", "wrong duration", "absolute", "missing deadline", "wrong deadline", "ambiguous wait", "spurious cancellation"} {
		t.Run(change, func(t *testing.T) {
			a, b := call(helper), call(sleep)
			b.Args = ir.Nodes{ir.NewNameAt(pos, pkg.Lookup("ns"), duration), ir.NewZero(pos, deadline)}
			leave := ir.NewReturnStmt(pos, nil)
			stop := ir.NewReturnStmt(pos, ir.Nodes{ir.NewBool(pos, true)})
			drop := call(other)
			upper := ir.NewIfStmt(pos, a, ir.Nodes{leave}, nil)
			lower := ir.NewIfStmt(pos, b, ir.Nodes{drop, stop}, nil)
			proof := cancellationProof{upper: {main, a, helper, ir.Nodes{leave}}, lower: {helper, b, sleep, ir.Nodes{drop, stop}}}
			main.Body = ir.Nodes{upper}
			ordinary := ir.NewReturnStmt(pos, ir.Nodes{ir.NewBool(pos, false)})
			helper.Body = ir.Nodes{lower, ordinary}
			switch change {
			case "lost guard":
				helper.Body = nil
			case "unconditional":
				helper.Body[0] = stop
			case "ignored result":
				main.Body[0] = a
			case "swapped":
				main.Body, helper.Body = helper.Body, main.Body
			case "reversed":
				upper.Cond = ir.NewUnaryExpr(pos, ir.ONOT, a)
			case "normal return":
				stop.Results[0] = ir.NewBool(pos, false)
			case "deferred":
				a.GoDefer = true
			case "duplicate":
				main.Body.Append(upper)
			case "inserted call":
				lower.Body[0] = call(other)
			case "hidden":
				lower.SetInit(ir.Nodes{call(sleep)})
			case "entry value":
				leave.Results = ir.Nodes{ir.NewBool(pos, true)}
			case "changed target":
				a.Fun = other.Nname
			case "else arm":
				upper.Else = ir.Nodes{leave}
			case "outside guard":
				helper.Body.Append(call(sleep))
			case "spurious cancellation":
				ordinary.Results[0] = ir.NewBool(pos, true)
			case "missing duration":
				b.Args = nil
			case "wrong duration":
				b.Args[0] = ir.NewBool(pos, true)
			case "absolute":
				b.Args = ir.Nodes{ir.NewZero(pos, duration), ir.NewNameAt(pos, pkg.Lookup("when"), deadline)}
			case "missing deadline":
				b.Args = b.Args[:1]
			case "wrong deadline":
				b.Args[1] = ir.NewZero(pos, duration)
			case "ambiguous wait":
				b.Args[1] = ir.NewNameAt(pos, pkg.Lookup("when"), deadline)
			case "removed cleanup":
				lower.Body = lower.Body[1:]
			}
			if got := proof.verify([]*ir.Func{main, helper}, helpers); got != (change == "valid" || change == "absolute") {
				t.Fatalf("cancellation proof accepted=%t", got)
			}
		})
	}
}

func TestCancelResultStorage(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("timer.results", "results")
	word, flag := types.Types[types.TINT], types.Types[types.TBOOL]
	field := func(t *types.Type) *types.Field { return types.NewField(pos, nil, t) }
	caller := ir.NewFunc(pos, pos, pkg.Lookup("worker"), types.NewSignature(nil, nil, nil))
	target := ir.NewFunc(pos, pos, pkg.Lookup("sleep"), types.NewSignature(nil, nil, []*types.Field{field(word), field(word), field(flag)}))
	for _, change := range []string{"valid", "user", "missing", "foreign", "alias", "reorder", "wrong type", "missing proof", "added argument", "effect", "reuse", "lost guard", "address taken", "unavailable", "wrong condition", "reordered guard"} {
		t.Run(change, func(t *testing.T) {
			slot := func(name string, t *types.Type) *ir.Name {
				x := ir.NewNameAt(pos, pkg.Lookup(name), t)
				x.Class, x.Curfn = ir.PAUTO, caller
				x.SetAutoTemp(true)
				x.SetTypecheck(1)
				return x
			}
			a, b, stop := slot("a", word), slot("b", word), slot("stop", flag)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, nil)
			call.SetType(target.Type().ResultsTuple())
			r := cancelResults{
				fields: map[*ir.Func][]*types.Field{target: {field(word), field(word)}},
				slots:  map[*ir.CallExpr]ir.Nodes{call: {a, b}},
			}
			as := ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{a, b, stop}, ir.Nodes{call})
			leave := ir.NewReturnStmt(pos, nil)
			test := ir.NewIfStmt(pos, stop, ir.Nodes{leave}, nil)
			guard := ir.NewBlockStmt(pos, ir.Nodes{as, test})
			proof := cancellationProof{guard: {caller: caller, target: target, call: call, body: ir.Nodes{leave}}}
			switch change {
			case "user":
				a.SetAutoTemp(false)
			case "missing":
				as.Lhs = as.Lhs[:2]
			case "foreign":
				b.Curfn = target
			case "alias":
				as.Lhs[1] = a
				r.slots[call][1] = a
			case "reorder":
				as.Lhs[0], as.Lhs[1] = b, a
			case "wrong type":
				r.fields[target][1] = field(flag)
			case "missing proof":
				delete(r.slots, call)
			case "added argument":
				call.Args.Append(a)
			case "effect":
				as.SetInit(ir.Nodes{ir.NewAssignStmt(pos, a, b)})
			case "reuse":
				proof[ir.NewBlockStmt(pos, guard.List)] = proof[guard]
			case "lost guard":
				delete(proof, guard)
			case "address taken":
				a.SetAddrtaken(true)
			case "unavailable":
				test.Body.Prepend(ir.NewAssignStmt(pos, ir.BlankNode, a))
			case "wrong condition":
				test.Cond = ir.NewBool(pos, false)
			case "reordered guard":
				guard.List[0], guard.List[1] = test, as
			}
			if got := r.verify(proof); got != (change == "valid") {
				t.Fatalf("result proof accepted=%t", got)
			}
		})
	}
}

// Progress and cancellation are separate obligations. An intact guard
// cannot prove progress if a continue can bypass it. A reachable poll
// cannot prove that cancellation releases the right owners.
func TestLoopPollProof(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, types.Types[types.TBOOL])})
	yield := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipYield"), sig)
	fn := ir.NewFunc(pos, pos, types.NewPkg("poll.audit", "poll").Lookup("main"), types.NewSignature(nil, nil, nil))
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, yield.Nname, nil)
	call.SetType(types.Types[types.TBOOL])
	ret := ir.NewReturnStmt(pos, nil)
	guard := ir.NewIfStmt(pos, call, ir.Nodes{ret}, nil)
	proof := cancellationProof{guard: {fn, call, yield, ir.Nodes{ret}}}
	next := ir.NewBranchStmt(pos, ir.OCONTINUE, nil)
	flag := ir.NewNameAt(pos, fn.Sym().Pkg.Lookup("flag"), types.Types[types.TBOOL])
	skip := ir.NewIfStmt(pos, flag, ir.Nodes{next}, nil)
	for _, tc := range []struct {
		name            string
		body            ir.Nodes
		progress, valid bool
	}{
		{"guard", ir.Nodes{guard}, true, true},
		{"continue before", ir.Nodes{skip, guard}, false, true},
		{"continue after", ir.Nodes{guard, skip}, true, true},
		{"removed", nil, false, false},
		{"duplicated", ir.Nodes{guard, guard}, true, false},
		{"unguarded", ir.Nodes{call}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loop := ir.NewForStmt(pos, nil, nil, nil, tc.body, false)
			fn.Body = ir.Nodes{loop}
			if got := scheduledLoop(loop); got != tc.progress {
				t.Errorf("progress = %v, want %v", got, tc.progress)
			}
			if got := proof.verify([]*ir.Func{fn}, nil); got != tc.valid {
				t.Errorf("guard valid = %v, want %v", got, tc.valid)
			}
		})
	}
}

// The counter guard may let many iterations run. Its scheduler call
// must carry cancellation, but it cannot certify unconditional progress.
func TestQuantumProof(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, types.Types[types.TBOOL])})
	target := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipQuantum"), sig)
	fn := ir.NewFunc(pos, pos, types.NewPkg("quantum.audit", "quantum").Lookup("main"), types.NewSignature(nil, nil, nil))
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, nil)
	call.SetType(types.Types[types.TBOOL])
	ret := ir.NewReturnStmt(pos, nil)
	guard := ir.NewIfStmt(pos, call, ir.Nodes{ret}, nil)
	proof := cancellationProof{guard: {fn, call, target, ir.Nodes{ret}}}
	loop := ir.NewForStmt(pos, nil, nil, nil, ir.Nodes{guard}, false)
	fn.Body = ir.Nodes{loop}
	if scheduledLoop(loop) || !proof.verify([]*ir.Func{fn}, nil) {
		t.Fatal("quantum must carry cancellation without establishing progress")
	}
	loop.Body = ir.Nodes{call}
	if proof.verify([]*ir.Func{fn}, nil) || (cancellationProof{}).verify([]*ir.Func{fn}, nil) {
		t.Fatal("accepted a scheduling call without its cleanup guard")
	}

	// Matching the budget can expose a loop's structural proof, but
	// cannot establish progress when the remaining body has none.
	budget := ir.NewNameAt(pos, fn.Sym().Pkg.Lookup("budget"), types.Types[types.TUINT32])
	budget.Class, budget.Curfn = ir.PAUTO, fn
	budget.SetAutoTemp(true)
	reset := func() *ir.AssignStmt { return ir.NewAssignStmt(pos, budget, ir.NewInt(pos, parallelWork)) }
	test := ir.NewBinaryExpr(pos, ir.OEQ, budget, ir.NewInt(pos, 0))
	charge := ir.NewIfStmt(pos, test, ir.Nodes{guard, reset()}, nil)
	step := ir.NewAssignOpStmt(pos, ir.OSUB, budget, ir.NewInt(pos, 1))
	loop.Body = ir.Nodes{charge, step}
	fn.Body = ir.Nodes{reset(), loop}
	if entry, body := progressCode(fn, loop); len(entry) != 1 || entry[0] != loop || len(body) != 0 || LoopProgress(fn, loop) {
		t.Fatal("invalid progress proof for charged empty loop")
	}
	check := func(name string) {
		t.Helper()
		if entry, body := progressCode(fn, loop); len(entry) != len(fn.Body) || len(body) != len(loop.Body) {
			t.Fatalf("ignored invalid quantum prologue: %s", name)
		}
	}
	budget.SetAutoTemp(false)
	check("user counter")
	budget.SetAutoTemp(true)
	step.AsOp = ir.OADD
	check("changed step")
	step.AsOp = ir.OSUB
	guard.Else = ir.Nodes{step}
	check("effect on continuation")
	guard.Else = nil
	guard.Body = nil
	check("missing cancellation return")
	guard.Body = ir.Nodes{ret}
	call.PtrInit().Append(step)
	check("hidden operand")
}

// A named result can already contain an observable value at a poll.
// The shutdown edge must discard it and may return only literal zeros.
func TestCancellationReturn(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("timer.exit", "exit")
	flag := types.Types[types.TBOOL]
	field := func() *types.Field { return types.NewField(pos, nil, flag) }
	fn := ir.NewFunc(pos, pos, pkg.Lookup("task"), types.NewSignature(nil, nil, []*types.Field{field(), field()}))
	value := ir.NewNameAt(pos, pkg.Lookup("v"), flag)
	value.Class, value.Curfn = ir.PPARAMOUT, fn
	zero, one := ir.NewZero(pos, flag), ir.NewBool(pos, true)
	for _, tc := range []struct {
		name       string
		results    ir.Nodes
		stop, want bool
	}{
		{"normal", ir.Nodes{value, zero}, false, true},
		{"shutdown", ir.Nodes{zero, one}, true, true},
		{"published result", ir.Nodes{value, one}, true, false},
		{"nonzero", ir.Nodes{one, one}, true, false},
		{"inverted", ir.Nodes{zero, zero}, true, false},
		{"spurious", ir.Nodes{zero, one}, false, false},
		{"missing", ir.Nodes{one}, true, false},
		{"wrong type", ir.Nodes{ir.NewZero(pos, types.Types[types.TINT]), one}, true, false},
	} {
		ret := ir.NewReturnStmt(pos, tc.results)
		if tc.stop {
			guard := ir.NewIfStmt(pos, one, ir.Nodes{ret}, nil)
			if got := frameStop(guard, fn); got != tc.want || frameShutdown(guard) {
				t.Errorf("%s: shutdown guard valid = %v, want %v", tc.name, got, tc.want)
			}
		}
		if got := cancelReturn(fn, ret, tc.stop); got != tc.want {
			t.Errorf("%s: accepted = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The guard audit must never admit a loop nest that the scheduler
// would instrument with a possible cancellation return. A mask gives
// an exact maximum, even if the incoming signed value is negative.
func FuzzGuardedRangeBudget(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.guardbudget", "budget")
	word := types.Types[types.TINT]
	sig := types.NewSignature(nil, nil, nil)
	f.Add(uint32(1), uint32(parallelWork))
	f.Add(uint32(1024), uint32(1025))
	f.Add(uint32(0), uint32(1))
	f.Add(uint32(parallelWork+1), uint32(0))
	f.Fuzz(func(t *testing.T, first, second uint32) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("work"), sig)
		x := ir.NewNameAt(pos, pkg.Lookup("x"), word)
		x.Curfn, x.Class = fn, ir.PAUTO
		loop := func(n uint32, body ir.Nodes) *ir.RangeStmt {
			v := ir.NewBinaryExpr(pos, ir.OAND, x, indexInt(int64(n)))
			v.SetType(word)
			v.SetTypecheck(1)
			return ir.NewRangeStmt(pos, nil, nil, v, body, false)
		}
		first &= 1<<31 - 1
		second &= 1<<31 - 1
		inner := loop(second, nil)
		outer := loop(first, ir.Nodes{inner})
		fn.Body = ir.Nodes{outer}
		audit := newMutexAudit(nil)
		audit.fn = fn
		ok := audit.statement(nil, outer, false)
		charged := quantumLoops(fn)
		pollOuter := first > parallelWork
		pollInner := uint64(max(1, first))*uint64(second) > parallelWork
		if charged[outer] != pollOuter || charged[inner] != pollInner || ok != (!pollOuter && !pollInner) || audit.trips != 0 {
			t.Fatalf("limits %d and %d, charged %t and %t, admitted %t, remaining work %d", first, second, charged[outer], charged[inner], ok, audit.trips)
		}
	})
}

// Empty record and array literals have no operands to evaluate after
// cleanup. Even an explicit zero field or an initializer is unexpected.
func TestCancellationAggregates(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("cancel.aggregate", "aggregate")
	word, flag := types.Types[types.TINT], types.Types[types.TBOOL]
	for _, op := range []ir.Op{ir.OARRAYLIT, ir.OSTRUCTLIT} {
		typ := types.NewArray(word, 2)
		wrong := ir.OSTRUCTLIT
		if op == ir.OSTRUCTLIT {
			typ = types.NewStruct([]*types.Field{types.NewField(pos, pkg.Lookup("n"), word)})
			wrong = ir.OARRAYLIT
		}
		types.CalcSize(typ)
		fields := []*types.Field{types.NewField(pos, nil, typ), types.NewField(pos, nil, flag)}
		fn := ir.NewFunc(pos, pos, pkg.Lookup(op.String()), types.NewSignature(nil, nil, fields))
		lit := ir.NewCompLitExpr(pos, op, typ, nil)
		ret := ir.NewReturnStmt(pos, ir.Nodes{lit, ir.NewBool(pos, true)})
		check := func(name string, want bool) {
			if got := cancelReturn(fn, ret, true); got != want {
				t.Errorf("%v %s: accepted = %v, want %v", op, name, got, want)
			}
		}
		check("empty", true)
		lit.List = ir.Nodes{ir.NewZero(pos, word)}
		check("explicit operand", false)
		lit.List = nil
		lit.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
		check("init", false)
		lit.SetInit(nil)
		lit.RType = ir.NewZero(pos, word)
		check("runtime type", false)
		lit.RType = nil
		lit.SetOp(wrong)
		check("wrong literal", false)
	}
}

// Cancellation may return only an inert nil header. Even a zero-length
// slice may still refer to storage released by the exiting frame.
func TestCancellationSliceExit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("cancel.slice", "slices")
	typ := types.NewSlice(types.Types[types.TUINT8])
	fields := []*types.Field{types.NewField(pos, nil, typ), types.NewField(pos, nil, types.Types[types.TBOOL])}
	fn := ir.NewFunc(pos, pos, pkg.Lookup("fetch"), types.NewSignature(nil, nil, fields))
	b := ir.NewNameAt(pos, pkg.Lookup("b"), typ)
	b.Class, b.Curfn = ir.PAUTO, fn
	v := ir.NewSliceExpr(pos, ir.OSLICE, b, nil, ir.NewInt(pos, 0), nil)
	v.SetType(typ)
	hidden := ir.NewConvExpr(pos, ir.OCONVNOP, typ, ir.NewNilExpr(pos, typ))
	hidden.SetInit(ir.Nodes{ir.NewAssignStmt(pos, b, ir.NewZero(pos, typ))})
	for _, tc := range []struct {
		name  string
		value ir.Node
		ok    bool
	}{
		{"nil", ir.NewZero(pos, typ), true},
		{"local", b, false},
		{"empty", v, false},
		{"hidden", hidden, false},
		{"different type", ir.NewZero(pos, types.NewSlice(types.Types[types.TUINT16])), false},
	} {
		ret := ir.NewReturnStmt(pos, ir.Nodes{tc.value, ir.NewBool(pos, true)})
		guard := ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{ret}, nil)
		if frameStop(guard, fn) != tc.ok || cancelReturn(fn, ret, true) != tc.ok {
			t.Errorf("%s: expected cancellation exit validity %t", tc.name, tc.ok)
		}
	}
}
