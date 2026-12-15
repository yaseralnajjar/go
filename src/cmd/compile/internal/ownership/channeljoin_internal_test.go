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
			if got := c.channelJoins(main).end(spawn, 1, len(body)); got != 2 {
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
		if got := c.channelJoins(main).end(spawn, 1, len(main.Body)); got != want {
			t.Fatalf("launch %d, capacity %d, drain %d: end %d, want %d", launch, capacity, drain, got, want)
		}
	})
}
