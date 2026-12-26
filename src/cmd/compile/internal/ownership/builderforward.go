// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Interface specialization can expose a method for which the unified
// reader saw no direct call. Materialize its typed body once, before
// lowerBuilders checks the operation just like a direct method.
func builderDelegates(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) map[*ir.Func][]*ir.Func {
	if base.Ctxt.Pkgpath != "main" {
		return nil
	}
	instances := make(map[*ir.Func]*ir.Func)
	for fn, method := range pkg.OwnershipMethodOrigins {
		if builderMethod(method) {
			instances[method] = fn
		}
	}
	// The early interface pass may have exposed method calls in the
	// middle of a frame as well as direct tail forwards. Give both the
	// same checked target used by the ordinary builder pass.
	users := make(map[*ir.Func][]*ir.Func)
	for _, fn := range pkg.Funcs {
		if !concreteBody(fn) {
			continue
		}
		ir.Visit(fn, func(n ir.Node) {
			call, ok := n.(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC || call.Fun.Op() != ir.OMETHEXPR || len(call.Fun.Init()) != 0 {
				return
			}
			target := staticTarget(call)
			if target == nil || !builderMethod(target) {
				return
			}
			sel := call.Fun.(*ir.SelectorExpr)
			if sel.Selection == nil || sel.X.Op() != ir.OTYPE || len(sel.X.Init()) != 0 || !types.Identical(sel.X.Type(), target.Type().Recv().Type) || !pkg.OwnershipTemplates[target] {
				reject(call, "forwarded builder method requires a verified template")
				return
			}
			if instances[target] == nil {
				instances[target] = read(pkg, target)
			}
			instance := instances[target]
			if !methodInstance(target, instance) || !types.Identical(call.Fun.Type(), instance.Type()) {
				reject(call, "forwarded builder method requires a matching body")
				return
			}
			call.Fun = instance.Nname
		})
		if target := builderForward(fn); target != nil {
			users[target] = append(users[target], fn)
		}
	}
	return users
}

// Each forwarding function has exactly one outgoing edge. Following
// the reverse edges from verified writes visits each such caller once.
// A cycle cannot establish a write by itself.
func forwardBuilderWrites(plans map[*ir.Func]builderPlan, users map[*ir.Func][]*ir.Func) {
	var work []*ir.Func
	for fn, plan := range plans {
		if builderWrite(plan.op) && len(users[fn]) != 0 {
			work = append(work, fn)
		}
	}
	for len(work) > 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		for _, caller := range users[fn] {
			plans[caller] = plans[fn]
			work = append(work, caller)
		}
	}
}

// Only a private helper of the form return f(receiver, input) can
// disappear. Both operands and both results must pass through unchanged.
// The caller still evaluates the original expressions in source order.
func builderForward(fn *ir.Func) *ir.Func {
	sig := fn.Type()
	if len(fn.Body) != 1 || sig.NumParams() != 2 || !sig.Param(0).Type.IsPtr() || !builderType(sig.Param(0).Type.Elem()) ||
		sig.NumResults() != 2 || !errorSignature(sig) || !concreteBody(fn) || sig.IsVariadic() || types.IsExported(fn.Sym().Name) ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 2 {
		return nil
	}
	inner := resultCallInit(ret.Results[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 || !verifiedResultTemps(fn, sig, inner, ret.Results) {
		return nil
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.GoDefer || call.IsDDD || call.RType != nil ||
		call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Args) != 2 || len(call.Fun.Init()) != 0 || !types.Identical(sig, call.Fun.Type()) {
		return nil
	}
	for i, p := range sig.Params() {
		x, ok := p.Nname.(*ir.Name)
		if !ok || x == nil || x.Curfn != fn || x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() || call.Args[i] != x {
			return nil
		}
	}
	return directTarget(call)
}
