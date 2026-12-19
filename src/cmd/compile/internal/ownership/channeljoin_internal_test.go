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

// Construct a private completion after literal lifting. Supply the
// actual range, allocation size and drain independently.
func testChannelJoin(pkg *types.Pkg, typ *types.Type, launch, capacity, drain int64) (*ir.Func, *ir.GoDeferStmt, taskChecks) {
	pos := src.NoXPos
	c, _, checks := testCycle(pkg.Lookup("done"), typ, launch, launch, capacity, drain)
	main := ir.NewFunc(pos, pos, pkg.Lookup("main"), types.NewSignature(nil, nil, nil))
	main.Body = ir.Nodes{c.done.Defn, c.launch, c.wait}
	signal := ir.NewNameAt(pos, pkg.Lookup("signal"), typ)
	param := types.NewField(pos, signal.Sym(), typ)
	param.Nname = signal
	worker := ir.NewFunc(pos, pos, pkg.Lookup("writer"), types.NewSignature(nil, []*types.Field{param}, nil))
	signal.Class, signal.Curfn = ir.PPARAM, worker
	checks.completion = map[*ir.Func]*ir.Name{worker: signal}
	spawn := c.launch.(*ir.RangeStmt).Body[0].(*ir.GoDeferStmt)
	spawn.Call = ir.NewCallExpr(pos, ir.OCALLFUNC, worker.Nname, ir.Nodes{c.done})
	return main, spawn, checks
}

func TestChannelJoinAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("channel.join", "join")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	for _, which := range []string{"late launch", "missing declaration", "skipped launch", "duplicate wait", "reordered wait", "unknown launch", "missing signal", "other argument", "wrong parameter", "premature receive", "worker alias", "extra launch", "empty drain", "hidden receive", "hidden alias", "foreign wait"} {
		t.Run(which, func(t *testing.T) {
			main, spawn, c := testChannelJoin(pkg, typ, 129, 129, 129)
			body := main.Body
			wait := body[2].(*ir.RangeStmt)
			recv := wait.Body[0]
			other := ir.NewNameAt(pos, pkg.Lookup("other"), typ)
			fn := directTarget(spawn.Call)
			if got := c.channelJoins(main).end(spawn, 1, len(body)).at; got != 2 {
				t.Fatalf("original join ended at %d", got)
			}
			switch which {
			case "late launch":
				main.Body = append(body, spawn)
			case "missing declaration":
				main.Body = body[1:]
			case "skipped launch":
				body[1] = ir.NewBlockStmt(pos, ir.Nodes{body[1]})
			case "duplicate wait":
				main.Body = append(body, wait)
			case "reordered wait":
				body[1], body[2] = body[2], body[1]
			case "unknown launch":
				delete(c.launches, spawn)
			case "missing signal":
				delete(c.completion, fn)
			case "other argument":
				spawn.Call.(*ir.CallExpr).Args[0] = other
			case "wrong parameter":
				c.completion[fn] = other
			case "premature receive":
				main.Body = ir.Nodes{body[0], body[1], recv, wait}
			case "worker alias":
				fn.Body = ir.Nodes{ir.NewUnaryExpr(pos, ir.ORECV, c.completion[fn])}
			case "extra launch":
				main.Body = ir.Nodes{body[0], spawn, body[1], wait}
			case "empty drain":
				wait.Body = nil
			case "hidden receive":
				spawn.SetInit(ir.Nodes{recv})
			case "hidden alias":
				body[1].(*ir.RangeStmt).RType = c.launches[spawn]
			case "foreign wait":
				c.waits[wait] = other
			}
			if len(c.channelJoins(main)) != 0 {
				t.Fatal("accepted altered join")
			}
		})
	}
}

func FuzzChannelJoins(f *testing.F) {
	initReleaseTestTypes()
	for _, n := range []int64{-1, 0, 1, 2, 64, 65, 129, maxTasks, maxTasks + 1, 1 << 62} {
		f.Add(n, n, n)
		f.Add(n, n-1, n)
		f.Add(n, n, n-1)
	}
	pkg := types.NewPkg("channel.join.fuzz", "joinfuzz")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	f.Fuzz(func(t *testing.T, launch, capacity, drain int64) {
		main, spawn, c := testChannelJoin(pkg, typ, launch, capacity, drain)
		want := len(main.Body)
		if launch >= 1 && launch <= maxTasks && launch == capacity && launch == drain {
			want = 2
		}
		if got := c.channelJoins(main).end(spawn, 1, len(main.Body)).at; got != want {
			t.Fatalf("launch %d, capacity %d, drain %d: end %d, want %d", launch, capacity, drain, got, want)
		}
		waiter := testWaiter(pkg, main, &c)
		point := c.channelJoins(main).end(spawn, 1, len(main.Body))
		if point.before(2, waiter) != (want == 2) || point.before(3, spawn) || point.before(3, waiter) {
			t.Fatalf("launch %d, capacity %d, drain %d: unexpected waiter ordering %+v", launch, capacity, drain, point)
		}
	})
}

// Replace the synchronous wait by a lifted goroutine whose first
// statement drains the same phase through a private parameter.
func testWaiter(pkg *types.Pkg, main *ir.Func, c *taskChecks) *ir.GoDeferStmt {
	pos := src.NoXPos
	wait := main.Body[2].(*ir.RangeStmt)
	done := c.waits[wait]
	receiver := ir.NewNameAt(pos, pkg.Lookup("receiver"), done.Type())
	param := types.NewField(pos, receiver.Sym(), done.Type())
	param.Nname = receiver
	fn := ir.NewFunc(pos, pos, pkg.Lookup("waiter"), types.NewSignature(nil, []*types.Field{param}, nil))
	receiver.Class, receiver.Curfn = ir.PPARAM, fn
	wait.Body[0].(*ir.UnaryExpr).X = receiver
	fn.Body = ir.Nodes{wait}
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{done})
	launch := ir.NewGoDeferStmt(pos, ir.OGO, call)
	main.Body[2] = launch
	c.waiters = map[*ir.GoDeferStmt]*ir.RangeStmt{launch: wait}
	return launch
}

func TestChannelWaiterAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("channel.waiter", "waiter")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	for _, which := range []string{"first", "short", "extra", "alias", "captured", "wrong argument", "receiver", "other worker", "label", "init", "repeated", "missing", "hidden", "premature", "twice", "other phase"} {
		t.Run(which, func(t *testing.T) {
			main, producer, c := testChannelJoin(pkg, typ, 129, 129, 129)
			launch := testWaiter(pkg, main, &c)
			point := c.channelJoins(main).end(producer, 1, len(main.Body))
			if !point.before(2, launch) || point.before(2, producer) || point.before(3, launch) || point.before(3, producer) {
				t.Fatal("join must order only this waiter")
			}
			fn := directTarget(launch.Call)
			w := c.waiters[launch]
			recv := w.Body[0].(*ir.UnaryExpr)
			param := recv.X.(*ir.Name)
			other := ir.NewNameAt(pos, pkg.Lookup("other"), typ)
			switch which {
			case "first":
				fn.Body = ir.Nodes{ir.NewBlockStmt(pos, nil), w}
			case "short":
				w.X = ir.NewInt(pos, 128)
			case "extra":
				w.X = ir.NewInt(pos, 130)
			case "alias":
				fn.Body = append(fn.Body, recv)
			case "captured":
				param.SetAddrtaken(true)
			case "wrong argument":
				launch.Call.(*ir.CallExpr).Args[0] = other
			case "receiver":
				recv.X = other
			case "other worker":
				param.Curfn = main
			case "label":
				w.Label = pkg.Lookup("again")
			case "init":
				recv.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
			case "repeated":
				main.Body[2] = ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 2), ir.Nodes{launch}, true)
			case "missing":
				delete(c.waiters, launch)
			case "hidden":
				w.RType = param
			case "premature":
				main.Body[1], main.Body[2] = launch, main.Body[1]
			case "twice":
				main.Body = append(main.Body, launch)
			case "other phase":
				c.waits[w] = other
			}
			if len(c.channelJoins(main)) != 0 {
				t.Fatal("accepted altered worker join")
			}
		})
	}
}

// A bounded launch count and the capacity bound are distinct facts.
// Compare the lifted arguments and the drain against the launch operand,
// even when several equal-typed scalar captures could be confused.
func FuzzWaiterCount(f *testing.F) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = new(ir.Package)
	f.Cleanup(func() { typecheck.Target = old })
	pos := src.NoXPos
	pkg := types.NewPkg("channel.waitercount", "waitercount")
	ch := types.NewChan(types.Types[types.TINT], types.Cboth)
	for _, capacity := range []int64{126, 127, 128, 254, 255, 256} {
		for i := range 4 {
			f.Add(capacity, uint8(i), uint8(i), uint8(i), false, false)
		}
	}
	f.Fuzz(func(t *testing.T, capacity int64, launch, argument, receive uint8, signed, mutate bool) {
		typ := types.Types[types.TUINT8]
		limit := int64(255)
		if signed {
			typ = types.Types[types.TINT8]
			limit = 127
		}
		main, producer, c := testChannelJoin(pkg, ch, limit, capacity, limit)
		waiter := testWaiter(pkg, main, &c)
		call := waiter.Call.(*ir.CallExpr)
		fn := directTarget(call)
		var locals, params [4]*ir.Name
		fields := []*types.Field{fn.Type().Param(0)}
		for i := range locals {
			x := ir.NewNameAt(pos, pkg.Lookup("n"), typ)
			x.Class, x.Curfn = ir.PAUTO, main
			locals[i] = x
			y := ir.NewNameAt(pos, pkg.Lookup("capture"), typ)
			y.Class, y.Curfn = ir.PPARAM, fn
			params[i] = y
			field := types.NewField(pos, y.Sym(), typ)
			field.Nname = y
			fields = append(fields, field)
		}
		fn.Nname.SetType(types.NewSignature(nil, fields, nil))
		for i := range locals {
			call.Args = append(call.Args, locals[(i+int(argument))%len(locals)])
		}
		original := locals[launch%4]
		main.Body[1].(*ir.RangeStmt).X = original
		c.waiters[waiter].X = params[receive%4]
		if mutate {
			main.Body = append(main.Body, ir.NewAssignStmt(pos, original, locals[(launch+1)%4]))
		}
		point := c.channelJoins(main).end(producer, 1, len(main.Body))
		want := !mutate && capacity == limit && launch%4 == (argument+receive)%4
		if point.before(2, waiter) != want || point.before(2, producer) || point.before(3, waiter) {
			t.Fatalf("capacity %d, launch %d, rotation %d, receiver %d, signed %t, changed %t: got %+v, want ordered %t", capacity, launch, argument, receive, signed, mutate, point, want)
		}
	})
}
