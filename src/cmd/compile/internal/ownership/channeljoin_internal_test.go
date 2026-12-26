// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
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
	main.Body = ir.Nodes{c.done.Defn, c.active[0], c.wait}
	signal := ir.NewNameAt(pos, pkg.Lookup("signal"), typ)
	param := types.NewField(pos, signal.Sym(), typ)
	param.Nname = signal
	worker := ir.NewFunc(pos, pos, pkg.Lookup("writer"), types.NewSignature(nil, []*types.Field{param}, nil))
	signal.Class, signal.Curfn = ir.PPARAM, worker
	checks.completion = map[*ir.Func]*ir.Name{worker: signal}
	spawn := c.active[0].(*ir.RangeStmt).Body[0].(*ir.GoDeferStmt)
	spawn.Call = ir.NewCallExpr(pos, ir.OCALLFUNC, worker.Nname, ir.Nodes{c.done})
	return main, spawn, checks
}

// A drain inside a range is a boundary only at the exit of that
// exact range. The public handle must outlive every invocation.
func TestCycleChannelAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("channel.cycle", "cycle")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	for _, change := range []string{
		"definition after loop", "local definition", "reassigned", "addressed",
		"foreign private", "hidden signal", "short drain", "different range", "wrong index",
	} {
		t.Run(change, func(t *testing.T) {
			main, spawn, c := testChannelJoin(pkg, typ, 129, 129, 129)
			q := ir.NewNameAt(pos, pkg.Lookup("q"), typ)
			decl := ir.NewAssignStmt(pos, q, ir.NewMakeExpr(pos, ir.OMAKECHAN, ir.NewInt(pos, 129), nil))
			decl.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, q)})
			decl.Def, q.Class, q.Curfn, q.Defn = true, ir.PAUTO, main, decl
			call := spawn.Call.(*ir.CallExpr)
			fn := directTarget(call)
			x := ir.NewNameAt(pos, pkg.Lookup("out"), typ)
			x.Class, x.Curfn = ir.PPARAM, fn
			field := types.NewField(pos, x.Sym(), typ)
			field.Nname = x
			fn.Nname.SetType(types.NewSignature(nil, []*types.Field{fn.Type().Param(0), field}, nil))
			call.Args = append(call.Args, q)
			outer := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 2), main.Body[1:], true)
			wait := outer.Body[1].(*ir.RangeStmt)
			done := c.waits[wait]
			c.cycles = map[*ir.RangeStmt]taskSchedule{outer: {{
				active: ir.Nodes{outer.Body[0]}, wait: wait, done: done, count: 129,
			}}}
			close := ir.NewUnaryExpr(pos, ir.OCLOSE, q)
			main.Body = ir.Nodes{main.Body[0], decl, outer, close}
			joins := c.channelJoins(main)
			end := joins.end(spawn, 2, main.Body)
			if !c.verifyCycleChannels(main, joins) || end.before(2, outer) || !end.before(3, close) {
				t.Fatal("missing or premature cycle boundary")
			}
			switch change {
			case "definition after loop":
				main.Body[1], main.Body[2] = outer, decl
			case "local definition":
				main.Body[1] = ir.NewBlockStmt(pos, ir.Nodes{decl})
			case "reassigned":
				main.Body = append(main.Body, ir.NewAssignStmt(pos, q, decl.Y))
			case "addressed":
				q.SetAddrtaken(true)
			case "foreign private":
				c.waits[ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 1), nil, false)] = q
			case "hidden signal":
				outer.RType = done
			case "short drain":
				wait.X = ir.NewInt(pos, 128)
			case "different range":
				main.Body[2] = ir.NewRangeStmt(pos, nil, nil, outer.X, outer.Body, true)
				if joins.end(spawn, 2, main.Body).before(3, close) {
					t.Fatal("join applied to another range")
				}
				return
			case "wrong index":
				if joins.end(spawn, 1, main.Body).before(3, close) {
					t.Fatal("join applied to another launch position")
				}
				return
			}
			if c.verifyCycleChannels(main, c.channelJoins(main)) {
				t.Fatal("accepted altered channel lifetime")
			}
		})
	}
}

func TestResultJoinAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("channel.result", "result")
	word := types.Types[types.TINT]
	typ := types.NewChan(word, types.Cboth)
	for _, change := range []string{
		"missing send", "after send", "early return", "hidden alias",
		"two signals", "descendant", "foreign destination", "discarded output", "missing proof",
	} {
		t.Run(change, func(t *testing.T) {
			main, spawn, c := testChannelJoin(pkg, typ, 1, 1, 1)
			main.Body[1] = spawn
			wait := main.Body[2].(*ir.RangeStmt)
			done := c.waits[wait]
			dst := ir.NewNameAt(pos, pkg.Lookup("result"), word)
			dst.Curfn, dst.Class = main, ir.PAUTO
			recv := wait.Body[0]
			store := ir.NewAssignStmt(pos, dst, recv)
			wait.Body[0] = store
			c.results = map[*ir.Name]*taskResult{done: {locals: []*ir.Name{dst}}}
			fn := directTarget(spawn.Call)
			signal := c.completion[fn]
			delete(c.completion, fn)
			send := ir.NewSendStmt(pos, signal, ir.NewInt(pos, 1))
			fn.Body = ir.Nodes{send}
			end, ok := c.channelJoins(main)[spawn]
			if !ok || end.at != 2 {
				t.Fatal("rejected terminal result")
			}
			group, ok := sharedJoin(main.Body, end)
			if !ok || group.Channel != done || len(group.Receives) != 1 || group.Receives[0].Op != store || group.Receives[0].Trips != wait.X {
				t.Fatal("lost the checked result exchange")
			}
			if _, ok := sharedJoin(main.Body, joinPoint{at: 2}); ok {
				t.Fatal("accepted an assignment without the result proof")
			}
			wait.Body[0] = ir.NewAssignStmt(pos, dst, recv)
			if _, ok := sharedJoin(main.Body, end); ok {
				t.Fatal("accepted a replacement result assignment")
			}
			wait.Body[0] = store
			switch change {
			case "missing send":
				fn.Body = nil
			case "after send":
				fn.Body = append(fn.Body, ir.NewBlockStmt(pos, nil))
			case "early return":
				fn.Body = ir.Nodes{ir.NewReturnStmt(pos, nil), send}
			case "hidden alias":
				r := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 1), nil, false)
				r.RType = signal
				fn.Body = ir.Nodes{r, send}
			case "two signals":
				c.completion[fn] = signal
			case "descendant":
				c.trees = map[*ir.GoDeferStmt]int64{spawn: 1}
			case "foreign destination":
				store.X = ir.NewNameAt(pos, pkg.Lookup("other"), word)
			case "discarded output":
				wait.Body[0] = recv
			case "missing proof":
				c.results = nil
			}
			if len(c.channelJoins(main)) != 0 {
				t.Fatal("accepted altered result")
			}
		})
	}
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
			if got := c.channelJoins(main).end(spawn, 1, body).at; got != 2 {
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
		if got := c.channelJoins(main).end(spawn, 1, main.Body).at; got != want {
			t.Fatalf("launch %d, capacity %d, drain %d: end %d, want %d", launch, capacity, drain, got, want)
		}
		waiter := testWaiter(pkg, main, &c)
		point := c.channelJoins(main).end(spawn, 1, main.Body)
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
	c.waiters = map[*ir.GoDeferStmt][]*ir.RangeStmt{launch: {wait}}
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
			point := c.channelJoins(main).end(producer, 1, main.Body)
			if !point.before(2, launch) || point.before(2, producer) || point.before(3, launch) || point.before(3, producer) {
				t.Fatal("join must order only this waiter")
			}
			fn := directTarget(launch.Call)
			w := c.waiters[launch][0]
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
	typecheck.Target = ir.NewPackage(true)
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
		c.waiters[waiter][0].X = params[receive%4]
		if mutate {
			main.Body = append(main.Body, ir.NewAssignStmt(pos, original, locals[(launch+1)%4]))
		}
		point := c.channelJoins(main).end(producer, 1, main.Body)
		want := !mutate && capacity == limit && launch%4 == (argument+receive)%4
		if point.before(2, waiter) != want || point.before(2, producer) || point.before(3, waiter) {
			t.Fatalf("capacity %d, launch %d, rotation %d, receiver %d, signed %t, changed %t: got %+v, want ordered %t", capacity, launch, argument, receive, signed, mutate, point, want)
		}
	})
}

// Build two phases independently, then route both private channels
// through a single worker. Change its body, captures and receive counts
// without changing the producer registrations.
func FuzzWaiterGroups(f *testing.F) {
	initReleaseTestTypes()
	for _, n := range []uint8{1, 64, 129} {
		for i := uint8(0); i < 8; i++ {
			f.Add(n, n, i)
		}
		f.Add(n, n-1, uint8(0))
		f.Add(n, n+1, uint8(0))
	}
	pos := src.NoXPos
	pkg := types.NewPkg("channel.waiter.groups", "groups")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	f.Fuzz(func(t *testing.T, count, drain, change uint8) {
		main, a, c := testChannelJoin(pkg, typ, 3, 3, 3)
		launch := testWaiter(pkg, main, &c)
		n := int64(count) + 1
		other, b, d := testChannelJoin(pkg, typ, n, n, int64(drain)+1)
		maps.Copy(c.launches, d.launches)
		maps.Copy(c.waits, d.waits)
		maps.Copy(c.completion, d.completion)
		main.Body = ir.Nodes{main.Body[0], main.Body[1], other.Body[0], other.Body[1], launch}
		call := launch.Call.(*ir.CallExpr)
		fn := directTarget(call)
		wait := other.Body[2].(*ir.RangeStmt)
		x := ir.NewNameAt(pos, pkg.Lookup("second"), typ)
		x.Class, x.Curfn = ir.PPARAM, fn
		field := types.NewField(pos, x.Sym(), typ)
		field.Nname = x
		fn.Nname.SetType(types.NewSignature(nil, []*types.Field{fn.Type().Param(0), field}, nil))
		call.Args = append(call.Args, c.waits[wait])
		wait.Body[0].(*ir.UnaryExpr).X = x
		fn.Body = append(fn.Body, wait)
		c.waiters[launch] = append(c.waiters[launch], wait)
		switch change % 8 {
		case 1:
			fn.Body = ir.Nodes{fn.Body[0], ir.NewBlockStmt(pos, nil), wait}
		case 2:
			call.Args[0], call.Args[1] = call.Args[1], call.Args[0]
		case 3:
			c.waiters[launch][1] = c.waiters[launch][0]
		case 4:
			fn.Body[0], fn.Body[1] = fn.Body[1], fn.Body[0]
		case 5:
			fn.Body = fn.Body[:1]
		case 6:
			wait.Body[0].(*ir.UnaryExpr).X = fn.Type().Param(0).Nname.(*ir.Name)
		case 7:
			main.Body[3], main.Body[4] = launch, main.Body[3]
		}
		joins := c.channelJoins(main)
		ordered := joins.end(a, 1, main.Body).before(4, launch) && joins.end(b, 3, main.Body).before(4, launch)
		if ordered != (count == drain && change%8 == 0) {
			t.Fatalf("count %d, drain %d, change %d: ordered %t", count, drain, change%8, ordered)
		}
	})
}

// Check the lowered join independently of the launch plan. The bound
// sizes the queue. Only the endpoint of the original prefix can supply
// the number of messages consumed by the wait.
func FuzzWorkerPrefix(f *testing.F) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	f.Cleanup(func() { typecheck.Target = old })
	pos := src.NoXPos
	pkg := types.NewPkg("channel.prefix", "prefix")
	typ := types.Types[types.TUINT8]
	ch := types.NewChan(types.Types[types.TINT], types.Cboth)
	buf := types.NewSlice(typ)
	for _, capacity := range []int64{254, 255, 256} {
		for mode := range uint8(5) {
			f.Add(capacity, uint8(0), mode)
		}
	}
	f.Fuzz(func(t *testing.T, capacity int64, low, mode uint8) {
		main, producer, c := testChannelJoin(pkg, ch, 255, capacity, 255)
		x := ir.NewNameAt(pos, pkg.Lookup("x"), buf)
		n := ir.NewNameAt(pos, pkg.Lookup("n"), typ)
		m := ir.NewNameAt(pos, pkg.Lookup("m"), typ)
		for _, v := range []*ir.Name{x, n, m} {
			v.Class, v.Curfn = ir.PAUTO, main
		}
		prefix := ir.NewSliceExpr(pos, ir.OSLICE, x, ir.NewInt(pos, int64(low)), n, nil)
		prefix.SetType(buf)
		loop := main.Body[1].(*ir.RangeStmt)
		wait := main.Body[2].(*ir.RangeStmt)
		loop.X, wait.X = prefix, n
		mode %= 5
		switch mode {
		case 1:
			wait.X = m
		case 2:
			main.Body.Append(ir.NewAssignStmt(pos, n, m))
		case 3:
			n.SetAddrtaken(true)
		case 4:
			prefix.High = m
		}
		_, joined := c.channelJoins(main)[producer]
		want := capacity == 255 && low == 0 && mode == 0
		if joined != want {
			t.Fatalf("capacity %d low %d mode %d: joined %t", capacity, low, mode, joined)
		}
	})
}

// The drain includes three parents and two children of each. Corrupt
// one side of the source-to-dispatch correspondence at a time.
func TestTaskTreeAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("channel.tree", "tree")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	for _, change := range []string{"valid", "root count", "site count", "multiplicity", "capture", "missing exit", "premature signal", "bypass", "wrong callee", "missing child", "extra reference", "short wait"} {
		t.Run(change, func(t *testing.T) {
			main, site, c := testChannelJoin(pkg, typ, 3, 9, 9)
			parent := directTarget(site.Call)
			p := c.completion[parent]
			childSignal := ir.NewNameAt(pos, pkg.Lookup("childSignal"), typ)
			field := types.NewField(pos, childSignal.Sym(), typ)
			field.Nname = childSignal
			child := ir.NewFunc(pos, pos, pkg.Lookup("child"), types.NewSignature(nil, []*types.Field{field}, nil))
			childSignal.Class, childSignal.Curfn = ir.PPARAM, child
			c.completion[child] = childSignal
			c.trees = map[*ir.GoDeferStmt]int64{site: 3}
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, child.Nname, ir.Nodes{p})
			launch := ir.NewGoDeferStmt(pos, ir.OGO, call)
			loop := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 2), ir.Nodes{launch}, false)
			parent.Body = ir.Nodes{loop}
			plan := childLaunch{signal: true, count: 2, sites: []childSite{{stmt: launch, target: child.Nname}}, indices: []childIndex{{base: 1, repeat: 2}}}
			switch change {
			case "root count":
				c.trees[site]++
			case "site count":
				plan.count--
			case "multiplicity":
				plan.indices[0].repeat--
			case "capture":
				call.Args[0] = c.launches[site]
			case "missing exit":
				delete(c.completion, child)
			case "premature signal":
				child.Body = ir.Nodes{ir.NewSendStmt(pos, childSignal, ir.NewInt(pos, 0))}
			case "bypass":
				plan.entry = child.Nname
			case "wrong callee":
				plan.sites[0].target = parent.Nname
			case "missing child":
				loop.Body = nil
			case "extra reference":
				parent.Body = append(parent.Body, ir.NewUnaryExpr(pos, ir.ORECV, p))
			case "short wait":
				main.Body[2].(*ir.RangeStmt).X = ir.NewInt(pos, 8)
			}
			check := func() {
				t.Helper()
				if got := c.verifyTrees(c.channelJoins(main), map[*ir.Func]childLaunch{parent: plan}); got != (change == "valid") {
					t.Fatalf("accepted = %v", got)
				}
			}
			check()

			// The same corruptions must fail inside a reusable phase.
			cycle := taskCycle{active: ir.Nodes{main.Body[1]}, wait: main.Body[2].(*ir.RangeStmt), done: c.launches[site], count: 9}
			outer := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 4), main.Body[1:], false)
			c.cycles = map[*ir.RangeStmt]taskSchedule{outer: {cycle}}
			main.Body = ir.Nodes{main.Body[0], outer}
			check()
			outer.Body = outer.Body[:1]
			if c.verifyTrees(c.channelJoins(main), map[*ir.Func]childLaunch{parent: plan}) {
				t.Fatal("accepted cycle with missing drain")
			}
		})
	}
}

// A conditional child has the same private handle as its root but
// never sends on it. Only the root can signal, after runtime retirement.
func TestDescendantJoinAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("channel.conditional", "conditional")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	for _, change := range []string{"valid", "premature child", "wrong root", "unjoined root", "count bound", "wrong edge", "missing launch", "wrong multiplier", "missing wait", "short drain", "hidden receive"} {
		t.Run(change, func(t *testing.T) {
			main, site, c := testChannelJoin(pkg, typ, 3, 3, 3)
			root := directTarget(site.Call)
			handle := c.completion[root]
			signal := ir.NewNameAt(pos, pkg.Lookup("childSignal"), typ)
			field := types.NewField(pos, signal.Sym(), typ)
			field.Nname = signal
			child := ir.NewFunc(pos, pos, pkg.Lookup("child"), types.NewSignature(nil, []*types.Field{field}, nil))
			signal.Class, signal.Curfn = ir.PPARAM, child
			c.completion[child] = signal
			c.trees = map[*ir.GoDeferStmt]int64{site: 1}
			c.joinRoot = map[*ir.Func]*ir.Func{root: root, child: root}
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, child.Nname, ir.Nodes{handle})
			launch := ir.NewGoDeferStmt(pos, ir.OGO, call)
			branch := ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{launch}, nil)
			root.Body = ir.Nodes{branch}
			c.registrations = map[*ir.Func][]registration{root: {{site: launch, limit: 1}}}
			plan := childLaunch{signal: true, count: 1, sites: []childSite{{stmt: launch, target: child.Nname}}}
			switch change {
			case "premature child":
				delete(c.joinRoot, child)
			case "wrong root":
				c.joinRoot[child] = child
			case "unjoined root":
				delete(c.joinRoot, root)
			case "count bound":
				plan.count++
			case "wrong edge":
				c.registrations[root][0].site = site
			case "missing launch":
				branch.Body = nil
			case "wrong multiplier":
				c.registrations[root][0].limit++
			case "missing wait":
				main.Body = main.Body[:2]
			case "short drain":
				main.Body[2].(*ir.RangeStmt).X = ir.NewInt(pos, 2)
			case "hidden receive":
				branch.SetInit(ir.Nodes{ir.NewUnaryExpr(pos, ir.ORECV, handle)})
			}
			if got := c.verifyTrees(c.channelJoins(main), map[*ir.Func]childLaunch{root: plan}); got != (change == "valid") {
				t.Fatalf("accepted = %v", got)
			}
		})
	}
}

// Construct the worker result independently of taskResult.restore.
// Even two identically typed fields are not interchangeable. A second
// receive hidden on a declaration or projection must not join the task.
func TestTaskRestoreAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("task.restore", "restore")
	word := types.Types[types.TINT]
	row := types.NewStruct([]*types.Field{types.NewField(pos, pkg.Lookup("a"), word), types.NewField(pos, pkg.Lookup("b"), word)})
	typ := types.NewChan(types.NewPtr(row), types.Cboth)
	for _, change := range []string{"truncated", "extra", "permuted", "repeated", "other message", "other destination", "declaration", "projection", "store", "second definition"} {
		t.Run(change, func(t *testing.T) {
			p, _, checks := testCycle(pkg.Lookup("done"), typ, 1, 1, 1, 1)
			a, b := ir.NewNameAt(pos, pkg.Lookup("first"), word), ir.NewNameAt(pos, pkg.Lookup("second"), word)
			checks.results = map[*ir.Name]*taskResult{p.done: {locals: []*ir.Name{a, b}}}
			msg := ir.NewNameAt(pos, pkg.Lookup("packet"), typ.Elem())
			decl := ir.NewDecl(pos, ir.ODCL, msg)
			recv := p.wait.Body[0]
			bind := ir.NewAssignStmt(pos, msg, recv)
			bind.Def, msg.Defn = true, bind
			bind.SetInit(ir.Nodes{decl})
			left, right := typecheck.DotField(pos, msg, 0), typecheck.DotField(pos, msg, 1)
			x, y := ir.NewAssignStmt(pos, a, left), ir.NewAssignStmt(pos, b, right)
			p.wait.Body = ir.Nodes{bind, x, y}
			if !p.validDrain(&checks) {
				t.Fatal("valid record delivery rejected")
			}
			switch change {
			case "truncated":
				p.wait.Body = p.wait.Body[:2]
			case "extra":
				p.wait.Body = append(p.wait.Body, recv)
			case "permuted":
				x.Y, y.Y = y.Y, x.Y
			case "repeated":
				y.Y = x.Y
			case "other message":
				right.X = ir.NewNameAt(pos, pkg.Lookup("other"), typ.Elem())
			case "other destination":
				y.X = a
			case "declaration":
				bind.SetInit(ir.Nodes{decl, recv})
			case "projection":
				left.SetInit(ir.Nodes{recv})
			case "store":
				y.SetInit(ir.Nodes{recv})
			case "second definition":
				x.Def = true
			}
			if p.validDrain(&checks) {
				t.Fatal("accepted altered record delivery")
			}
		})
	}
}
