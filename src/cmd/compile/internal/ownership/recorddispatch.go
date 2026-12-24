// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A method can use a stored interface without passing the surrounding
// record across the call. Project the receiver and arguments together.
// Later passes still have to resolve every concrete target, validate
// the borrow of each buffer, and infer the error convention.
func (v *recordVerifier) dispatchCall(call *ir.CallExpr) bool {
	if call == nil || call.Op() != ir.OCALLINTER || call.GoDefer || call.IsDDD ||
		call.DeferAt != nil || call.RType != nil || len(call.Init()) != 0 || len(call.KeepAlive) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ir.SelectorExpr)
	if !ok || sel.Op() != ir.ODOTINTER || sel.Selection == nil || sel.Prealloc != nil || len(sel.Init()) != 0 ||
		!v.boundField(sel.X) || !interfaceParameterType(sel.X.Type()) ||
		!slices.Contains(sel.X.Type().AllMethods(), sel.Selection) {
		return false
	}
	sig := sel.Type()
	if sig.IsVariadic() || sig.NumParams() != len(call.Args) || !scalarResults(sig) && !errorSignature(sig) {
		return false
	}
	for i, arg := range call.Args {
		t := sig.Param(i).Type
		if !types.Identical(t, arg.Type()) || !v.value(arg, t) && !v.buffer(arg) {
			return false
		}
	}
	v.specialized = true
	return true
}

// Bounds are expressions in the original frame. Keep the slice operation
// at the call, including any bounds failure, instead of hoisting a view.
func (v *recordVerifier) buffer(n ir.Node) bool {
	if !view(n.Type()) || len(n.Init()) != 0 {
		return false
	}
	if s, ok := n.(*ir.SliceExpr); ok {
		if s.Op() != ir.OSLICE && s.Op() != ir.OSLICE3 || s.Bounded() || !v.buffer(s.X) {
			return false
		}
		for _, b := range [...]ir.Node{s.Low, s.High, s.Max} {
			if b != nil && (!b.Type().IsInteger() || !v.value(b, b.Type())) {
				return false
			}
		}
		return true
	}
	if x, ok := n.(*ir.Name); ok {
		return v.buffers.Has(x)
	}
	return v.boundField(n)
}

// A copy can mutate storage and can fail while evaluating a bound.
// Keep it as a statement or the sole RHS, never a scalar query. The
// caller checks both borrows and all bounds after projection.
func (v *recordVerifier) copyBuffer(n ir.Node) bool {
	e, ok := n.(*ir.BinaryExpr)
	if !ok || e.Op() != ir.OCOPY || len(e.Init()) != 0 || e.Type() != types.Types[types.TINT] ||
		!v.buffer(e.X) || !v.buffer(e.Y) || !types.Identical(e.X.Type().Elem(), e.Y.Type().Elem()) {
		return false
	}
	t := e.X.Type().Elem()
	if t.HasShape() || e.RType != nil && !staticAddr(e.RType, reflectdata.TypeLinksym(t)) {
		return false
	}
	v.specialized = true
	return true
}

func (v *recordVerifier) dispatch(values ir.Nodes) bool {
	call := resultInvocation(values)
	if !v.dispatchCall(call) || call.Fun.Type().NumResults() != len(values) {
		return false
	}
	if len(values) == 1 {
		return types.Identical(values[0].Type(), call.Fun.Type().Result(0).Type)
	}
	return verifiedResultTemps(v.fn, call.Fun.Type(), resultCallInit(values[0]), values)
}

// Give the entire result a private binding before writing any caller
// destination. The same operation is used for joined exits and for
// nested transfers with aliased record arguments.
func bindRecordCall(fn *ir.Func, call *ir.CallExpr, body *ir.Nodes) ir.Nodes {
	pos := call.Pos()
	if call.Fun.Type().NumResults() == 1 {
		as := ir.NewAssignStmt(pos, nil, call)
		x := bindOwnerSlot(fn, as, call.Type())
		body.Append(typecheck.Stmt(as))
		return ir.Nodes{x}
	}
	as := ir.NewAssignListStmt(pos, ir.OAS2, nil, callValues(fn, call))
	as.Def = true
	for _, r := range call.Fun.Type().Results() {
		as.Lhs.Append(declareOwnerSlot(fn, as, r.Type))
	}
	body.Append(typecheck.Stmt(as))
	return as.Lhs
}
