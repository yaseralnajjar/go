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
	sleep := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSleep"), types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, duration)}, sig.Results()))
	other := ir.NewFunc(pos, pos, pkg.Lookup("other"), sig)
	helpers := map[*ir.Func]bool{helper: true}
	call := func(fn *ir.Func) *ir.CallExpr {
		x := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		x.SetType(flag)
		return x
	}
	for _, change := range []string{"valid", "lost guard", "unconditional", "ignored result", "swapped", "reversed", "normal return", "deferred", "duplicate", "inserted call", "hidden", "entry value", "changed target", "else arm", "outside guard", "removed cleanup", "missing duration", "wrong duration", "spurious cancellation"} {
		t.Run(change, func(t *testing.T) {
			a, b := call(helper), call(sleep)
			b.Args = ir.Nodes{ir.NewNameAt(pos, pkg.Lookup("ns"), duration)}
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
			case "removed cleanup":
				lower.Body = lower.Body[1:]
			}
			if got := proof.verify([]*ir.Func{main, helper}, helpers); got != (change == "valid") {
				t.Fatalf("cancellation proof accepted=%t", got)
			}
		})
	}
}
