// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A method that overwrites its receiver can initialize a fresh object.
// It does not confer permission to replace the contents of a live one.
func initializerMethod(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() == nil || !recordReceiver(sig.Recv().Type) || sig.NumResults() != 0 ||
		sig.HasShape() || sig.IsVariadic() || fn.Wrapper() || fn.ABIWrapper() ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	// Distinguish stored receiver initialization from an ordinary
	// transfer of an error result or a synchronous callback.
	for _, p := range sig.Params() {
		if interfaceParameterType(p.Type) {
			for _, f := range sig.Recv().Type.Elem().Fields() {
				if types.Identical(p.Type, f.Type) {
					return true
				}
			}
		}
	}
	return false
}

func initializerBody(fn *ir.Func) *recordInit {
	if !concreteDeclaration(fn) || len(fn.Body) != 1 {
		return nil
	}
	params := fn.Type().RecvParams()
	as, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || as.Def || len(as.Init()) != 0 || len(params) < 2 {
		return nil
	}
	star, ok := as.X.(*ir.StarExpr)
	if !ok || star.Op() != ir.ODEREF || len(star.Init()) != 0 || star.X != params[0].Nname || !recordReceiver(star.X.Type()) {
		return nil
	}
	return recordInitializer(as.Y, star.X.Type(), params[1:])
}

func initializedObject(fn *ir.Func, body ir.Nodes, result ir.Node, methods map[*ir.Func]*recordInit) *ir.AddrExpr {
	as, ok := body[0].(*ir.AssignStmt)
	if !ok || !as.Def || as.X != result || as.Y == nil || as.Y.Op() != ir.ONEW || !recordAllocation(fn, as.Y) {
		return nil
	}
	x := recordLocal(fn, as)
	if x == nil || x.Defn != as || !recordDecl(as, x) {
		return nil
	}
	call, ok := body[1].(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.IsDDD || call.GoDefer || call.RType != nil ||
		call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Args) == 0 || call.Args[0] != x {
		return nil
	}
	target := directTarget(call)
	if sel, ok := call.Fun.(*ir.SelectorExpr); ok && sel.Op() == ir.OMETHEXPR && len(sel.Init()) == 0 && sel.Selection != nil && types.IdenticalStrict(sel.X.Type(), x.Type()) {
		if name := ir.MethodExprName(sel); name != nil {
			target = name.Func
		}
	}
	plan := methods[target]
	if plan == nil || len(plan.slots) != len(call.Args)-1 || !types.IdenticalStrict(plan.lit.Type(), x.Type().Elem()) {
		return nil
	}
	// Moving pure parameters is harmless. Keep allocation and fault
	// order among all other arguments. checkedTree rechecks the values.
	last := -1
	for i, arg := range call.Args[1:] {
		if constructorOperand(fn, arg) {
			continue
		}
		if plan.slots[i] <= last {
			return nil
		}
		last = plan.slots[i]
	}
	lit := plan.bind(call, call.Args[1:])
	return typecheck.Expr(ir.NewAddrExpr(call.Pos(), lit)).(*ir.AddrExpr)
}
