// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func callbackTimer(fn *ir.Func) bool {
	if fn == nil || fn.Sym().Pkg.Path != "time" || fn.Sym().Name != "AfterFunc" || fn.Sym().Linkname != "" {
		return false
	}
	sig := fn.Type()
	if sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || sig.NumParams() != 2 || !durationType(sig.Param(0).Type, fn.Sym().Pkg) ||
		sig.NumResults() != 1 || !timerPointer(sig.Result(0).Type) {
		return false
	}
	f := sig.Param(1).Type
	return f.IsKind(types.TFUNC) && f.Sym() == nil && f.Recv() == nil && !f.HasShape() && !f.IsVariadic() && f.NumParams() == 0 && f.NumResults() == 0
}

// Register the deadline in the caller's evaluation context. Give the
// callback a worker of its own so its captures, cancellation and exits
// follow the same checks as an explicit go statement. The controller
// retains only the right to prevent this particular callback from starting.
func lowerCallbackTimers(pkg *ir.Package, main *ir.Func) {
	if !ir.Any(main, func(n ir.Node) bool { return n.Op() == ir.OCALLFUNC && callbackTimer(directTarget(n)) }) {
		return
	}
	gates := make(map[*ir.Name]*ir.Name)
	var body ir.Nodes
	for _, stmt := range main.Body {
		var x *ir.Name
		expr := stmt
		if as, ok := stmt.(*ir.AssignStmt); ok {
			expr = as.Y
			x, _ = as.X.(*ir.Name)
			if x == nil || !as.Def || x.Defn != as || !recordDecl(as, x) || x.Addrtaken() || ir.Reassigned(x) || !sourceName(main, x) {
				body.Append(stmt)
				continue
			}
		}
		call, ok := expr.(*ir.CallExpr)
		if !ok || !callbackTimer(directTarget(call)) {
			body.Append(stmt)
			continue
		}
		if !frameOperation(call) || call.Reshape || len(call.Args) != 2 || !types.IdenticalStrict(call.Args[0].Type(), call.Fun.Type().Param(0).Type) {
			reject(call, "time.AfterFunc requires a direct duration and callback")
			return
		}
		task := groupTask(pkg, main, call)
		if task == nil {
			reject(call, "time.AfterFunc requires a function or a checked worker literal")
			return
		}
		pos := call.Pos()
		as := ir.NewAssignStmt(pos, nil, timerDeadline(call.Args[0]))
		when := bindOwnerSlot(main, as, types.Types[types.TUINT64])
		gate := main.NewLocal(pos, typecheck.LookupNum(".timerSignal", len(main.Dcl)), types.NewChan(types.NewStruct(nil), types.Cboth))
		if x != nil {
			gates[x] = gate
		}
		body.Append(typecheck.Stmt(as), makeWorkerChannel(gate, 0))
		body.Append(timerWorker(pos, task, gate, when))
	}
	main.Body = body
	if len(gates) == 0 {
		return
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		switch v := n.(type) {
		case *ir.CallExpr:
			if sel, ok := v.Fun.(*ir.SelectorExpr); ok && sel.Op() == ir.OMETHEXPR && len(sel.Init()) == 0 &&
				frameOperation(v) && len(v.Args) == 1 && timerMethod(writerTarget(sel)) {
				x, _ := v.Args[0].(*ir.Name)
				if gate := gates[x]; gate != nil {
					return cancelSignal(v.Pos(), gate, defaultCancel)
				}
			}
		case *ir.Name:
			if gates[v] != nil {
				reject(v, "time.AfterFunc handle requires a direct Stop on its original timer")
			}
		case *ir.ClosureExpr:
			for _, v := range v.Func.ClosureVars {
				if gates[v.Canonical()] != nil {
					reject(v, "time.AfterFunc handle must remain with its controller")
				}
			}
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for i, stmt := range main.Body {
		main.Body[i] = edit(stmt)
	}
	main.Dcl = slices.DeleteFunc(main.Dcl, func(x *ir.Name) bool { return gates[x] != nil })
}

func signalCall(pos src.XPos, name string, ch *ir.Name, args ...ir.Node) *ir.CallExpr {
	handle := typecheck.ConvNop(ch, types.Types[types.TUNSAFEPTR])
	return typecheck.Call(pos, typecheck.LookupRuntime(name), append(ir.Nodes{handle}, args...), false).(*ir.CallExpr)
}

// Source-level callers can only stop the timer. The scheduler alone
// may attribute a close to expiry.
func cancelSignal(pos src.XPos, gate *ir.Name, outcome int64) *ir.CallExpr {
	return signalCall(pos, "ownershipTimerClaim", gate, ir.NewInt(pos, outcome))
}

// A deadline without a callback needs only the wait. In both cases the
// scheduler owns the timer and its worker captures two immutable values.
func timerWorker(pos src.XPos, task *ir.Func, gate, when *ir.Name) ir.Node {
	ir.WithFunc(task, func() {
		ch := ir.NewClosureVar(pos, task, gate)
		deadline := ir.NewClosureVar(pos, task, when)
		wait := signalCall(pos, "ownershipTimerWait", ch, deadline)
		if len(task.Body) == 0 {
			task.Body = ir.Nodes{wait}
			return
		}
		stopped := ir.NewUnaryExpr(pos, ir.ONOT, wait)
		exit := ir.NewReturnStmt(pos, nil)
		task.Body.Prepend(typecheck.Stmt(ir.NewIfStmt(pos, stopped, ir.Nodes{exit}, nil)))
	})
	spawn := ir.NewGoDeferStmt(pos, ir.OGO, typecheck.Call(pos, task.OClosure, nil, false))
	spawn.SetTypecheck(1)
	return spawn
}

// Recheck the final handles, including both slot indices and the common
// table size. A reversed edge could create a cycle during cancellation.
func signalLink(fn *ir.Func, call *ir.CallExpr) (parent, child *ir.Name) {
	if !frameMain(fn) || !plainRuntimeCall(call, "ownershipSignalLink", 2) {
		return nil, nil
	}
	var slots [2]*ir.CallExpr
	var names [2]*ir.Name
	for i, arg := range call.Args {
		ch := schedulerChannel(fn, arg)
		if ch == nil || ch.Class != ir.PAUTO || !EmptyStruct(ch.Type().Elem()) || ch.Type().ChanDir() != types.Cboth {
			return nil, nil
		}
		makeChan := ch.Defn.(*ir.AssignStmt).Y.(*ir.ConvExpr).X.(*ir.CallExpr)
		if bound(makeChan.Args[2], -1) != 0 {
			return nil, nil
		}
		slots[i], names[i] = makeChan, ch
	}
	if bound(slots[0].Args[0], -1) >= bound(slots[1].Args[0], -1) || bound(slots[0].Args[1], -1) != bound(slots[1].Args[1], -1) {
		return nil, nil
	}
	return names[0], names[1]
}

// Only the controller can stop a pending timer. Its worker sees the
// same signal and a by-value copy of the absolute deadline.
func callbackChannel(fn *ir.Func, call *ir.CallExpr, name string) *ir.Name {
	switch name {
	case "ownershipSignalDeadline":
		if !frameMain(fn) || !plainRuntimeCall(call, name, 4) || call.Args[1].Type() != types.Types[types.TUINT64] ||
			call.Args[2].Type() != types.Types[types.TBOOL] || !validContextOutcome(call.Args[3], contextExpired) {
			return nil
		}
	case "ownershipChildCause":
		if !handoffWorker(fn) || !plainRuntimeCall(call, name, 3) || call.Args[1].Type() != types.Types[types.TUINT64] || call.Args[2].Type() != types.Types[types.TINT] {
			return nil
		}
	case "ownershipSignalCause":
		if !frameMain(fn) && !handoffWorker(fn) || !plainRuntimeCall(call, name, 1) {
			return nil
		}
	case "ownershipTimerWait":
		if !handoffWorker(fn) || !plainRuntimeCall(call, name, 2) {
			return nil
		}
		when, ok := call.Args[1].(*ir.Name)
		if !ok || when.Curfn != fn || when.Class != ir.PPARAM || when.Type() != types.Types[types.TUINT64] || when.Addrtaken() || ir.Reassigned(when) {
			return nil
		}
	case "ownershipTimerClaim":
		if !frameMain(fn) && !handoffWorker(fn) || !plainRuntimeCall(call, name, 2) || !validContextOutcome(call.Args[1], contextCanceled) {
			return nil
		}
	default:
		return nil
	}
	ch := schedulerChannel(fn, call.Args[0])
	if ch == nil || !EmptyStruct(ch.Type().Elem()) || ch.Type().ChanDir() != types.Cboth {
		return nil
	}
	return ch
}
