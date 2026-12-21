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

// Compare the close plan with a sequential model. One group starts with
// send access. Wait returns it to main. Launching the closer relinquishes
// it permanently. A delegated waiter both joins the writers and closes
// the channel. A one-value pointer receive also requires an open channel.
func FuzzChannelCloseHandoff(f *testing.F) {
	initReleaseTestTypes()
	old := types.LocalPkg
	pkg := types.NewPkg("close.handoff", "handoff")
	types.LocalPkg = pkg
	f.Cleanup(func() { types.LocalPkg = old })
	for _, seq := range []string{"swc", "wcs", "cws", "wcr", "wcw", "wcc", "cc", "sc", "swrcx", "d", "sd", "ds", "dw", "wd", "dr", "dd", "dc", "cd"} {
		f.Add(seq, true, false)
		f.Add(seq, false, true)
	}
	f.Fuzz(func(t *testing.T, seq string, pointers, deferred bool) {
		if len(seq) > 64 {
			return
		}
		pos := src.NoXPos
		word := types.Types[types.TINT]
		elem := word
		if pointers {
			elem = types.NewPtr(word)
		}
		typ := types.NewChan(elem, types.Cboth)
		ch := ir.NewNameAt(pos, pkg.Lookup("ch"), typ)
		other := ir.NewNameAt(pos, pkg.Lookup("other"), typ)
		value := ir.NewNameAt(pos, pkg.Lookup("v"), elem)
		send := func(c *ir.Name) ir.Node { return ir.NewSendStmt(pos, c, value) }

		main, spawn, tasks := testChannelJoin(pkg, types.NewChan(word, types.Cboth), 2, 2, 2)
		wait := main.Body[2]
		// Give the delegated drain a distinct statement. A second
		// consumer of the same phase must invalidate the close.
		done := tasks.waits[wait]
		recv := ir.NewUnaryExpr(pos, ir.ORECV, done)
		drain := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 2), ir.Nodes{recv}, false)
		tasks.waits[drain] = done
		main.Body[2] = drain
		delegated := testWaiter(pkg, main, &tasks)
		main.Body = main.Body[:2]
		// Add a user channel alongside the private completion argument.
		call := spawn.Call.(*ir.CallExpr)
		writer := directTarget(call)
		param := func(name string) *types.Field {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			p := types.NewField(pos, x.Sym(), typ)
			p.Nname = x
			return p
		}
		out := param("out")
		writer.Nname.SetType(types.NewSignature(nil, []*types.Field{writer.Type().Param(0), out}, nil))
		call.Args = append(call.Args, ch)
		writer.Body = ir.Nodes{send(out.Nname.(*ir.Name))}
		dst := param("dst")
		closer := ir.NewFunc(pos, pos, pkg.Lookup("finish"), types.NewSignature(nil, []*types.Field{dst}, nil))
		end := ir.NewUnaryExpr(pos, ir.OCLOSE, dst.Nname.(*ir.Name))
		closer.Body = ir.Nodes{end}
		if deferred {
			closer.Body[0] = ir.NewGoDeferStmt(pos, ir.ODEFER, end)
		}
		worker := directTarget(delegated.Call)
		dstWait := param("dstWait")
		worker.Nname.SetType(types.NewSignature(nil, []*types.Field{worker.Type().Param(0), dstWait}, nil))
		finish := ir.NewUnaryExpr(pos, ir.OCLOSE, dstWait.Nname.(*ir.Name))
		var closeStmt ir.Node = finish
		if deferred {
			closeStmt = ir.NewGoDeferStmt(pos, ir.ODEFER, finish)
		}
		worker.Body = append(worker.Body, closeStmt)
		delegated.Call.(*ir.CallExpr).Args = append(delegated.Call.(*ir.CallExpr).Args, ch)
		var joined, closed, invalid bool
		for _, op := range []byte(seq) {
			var stmt ir.Node
			switch op {
			case 'w':
				invalid = invalid || joined
				joined = true
				stmt = wait
			case 'd':
				invalid = invalid || joined || closed
				joined, closed = true, true
				stmt = delegated
			case 'c':
				invalid = invalid || !joined || closed
				closed = true
				stmt = ir.NewGoDeferStmt(pos, ir.OGO, ir.NewCallExpr(pos, ir.OCALLFUNC, closer.Nname, ir.Nodes{ch}))
			case 's':
				invalid = invalid || closed
				stmt = send(ch)
			case 'r':
				invalid = invalid || closed && pointers
				stmt = ir.NewAssignStmt(pos, value, ir.NewUnaryExpr(pos, ir.ORECV, ch))
			default:
				stmt = send(other)
			}
			main.Body = append(main.Body, stmt)
		}
		closes := mainProtocol(main, &tasks, nil).closes
		got := closes[end] || closes[finish]
		if want := closed && !invalid; got != want {
			t.Fatalf("sequence %q, pointers %t, deferred %t: close = %t, want %t", seq, pointers, deferred, got, want)
		}
	})
}
