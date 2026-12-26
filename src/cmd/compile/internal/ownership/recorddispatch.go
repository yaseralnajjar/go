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

// Before composing any calls, distinguish forwarded inputs from
// interfaces used for dispatch or type assertions inside a method.
// Composition rewrites the body in place, so leave those other roles
// to ordinary interface specialization. The verifier below checks
// each operand and the full calling convention after composition.
func recordForwardingInputs(fn *ir.Func) bool {
	var inputs ir.NameSet
	for _, p := range fn.Type().Params() {
		if templateParameter(p.Type) {
			x, ok := p.Nname.(*ir.Name)
			if !ok {
				return false
			}
			inputs.Add(x)
		}
	}
	if len(inputs) == 0 {
		return true
	}
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
			if x, ok := child.(*ir.Name); ok && inputs.Has(x) {
				if as, ok := n.(*ir.AssignStmt); ok && as.Y == x && as.X.Op() == ir.ODOTPTR {
					return false // recordAccessBody must verify the field
				}
				if sel, ok := n.(*ir.SelectorExpr); ok && sel.Op() == ir.ODOTINTER && sel.X == x {
					return !recordTransferInputs(fn, false) // keep ordinary borrowed receivers intact
				}
				call, ok := n.(*ir.CallExpr)
				return !ok || call.Op() != ir.OCALLFUNC || !slices.Contains(call.Args, child)
			}
			return invalid(child)
		})
	}
	body := fn.Body
	if recordIdentityGuard(fn) {
		body = body[1:]
	}
	return !slices.ContainsFunc(body, invalid)
}

// A synchronous dispatch can use either a stored receiver or an
// interface argument saved at the call. The concrete receiver is
// resolved only after both have been projected into the caller.
func (v *recordVerifier) dispatchReceiver(n ir.Node) bool {
	if len(n.Init()) != 0 || !interfaceParameterType(n.Type()) {
		return false
	}
	if x, ok := n.(*ir.Name); ok {
		return v.interfaces.Has(x)
	}
	return v.boundField(n)
}

// A method can use a stored interface or function without passing the surrounding
// record across the call. Project the receiver and arguments together.
// Later passes still have to resolve every concrete target, validate
// the borrow of each buffer, and infer the error convention.
func (v *recordVerifier) dispatchCall(call *ir.CallExpr) bool {
	if call == nil || call.Fun == nil || call.GoDefer || call.IsDDD || call.DeferAt != nil ||
		call.RType != nil || len(call.Init()) != 0 || len(call.KeepAlive) != 0 || len(call.Fun.Init()) != 0 {
		return false
	}
	sig := call.Fun.Type()
	field := call.Op() == ir.OCALLFUNC && v.boundField(call.Fun)
	switch call.Op() {
	case ir.OCALLINTER:
		sel, ok := call.Fun.(*ir.SelectorExpr)
		if !ok || sel.Op() != ir.ODOTINTER || sel.Selection == nil || sel.Prealloc != nil ||
			!v.dispatchReceiver(sel.X) ||
			!slices.Contains(sel.X.Type().AllMethods(), sel.Selection) {
			return false
		}
	case ir.OCALLFUNC:
		if field {
			// The caller resolves the field only after projection. Require
			// the argument and result convention of the original call.
			if !callbackContract(sig) || sig.NumResults() > 1 && call.Type() != sig.ResultsTuple() {
				return false
			}
			break
		}
		// A helper may combine stored receivers with interface inputs.
		// Preserve the call until all fields and arguments are bound.
		fn := directTarget(call)
		if fn == nil || !interfaceTemplate(fn) || fn.Type() != sig {
			return false
		}
	default:
		return false
	}
	if sig.IsVariadic() || sig.NumParams() != len(call.Args) || !field && !scalarResults(sig) && !errorSignature(sig) {
		return false
	}
	for i, arg := range call.Args {
		t := sig.Param(i).Type
		if !types.Identical(t, arg.Type()) {
			return false
		}
		if templateParameter(t) {
			if x, ok := arg.(*ir.Name); ok && v.interfaces.Has(x) && len(x.Init()) == 0 {
				continue
			}
			if !v.boundField(arg) {
				return false
			}
		} else if !v.value(arg, t) && !v.buffer(arg) && !(t.IsBoolean() && v.condition(arg)) {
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
		return v.bounds(s)
	}
	if x, ok := n.(*ir.Name); ok {
		return v.buffers.Has(x)
	}
	return v.boundField(n)
}

func (v *recordVerifier) bounds(s *ir.SliceExpr) bool {
	for _, b := range [...]ir.Node{s.Low, s.High, s.Max} {
		if b != nil && (!b.Type().IsInteger() || !v.value(b, b.Type())) {
			return false
		}
	}
	return true
}

// A string can supply bytes for a copy or append. Keep the original
// bounds in the caller and never expose a mutable view of the text.
func (v *recordVerifier) text(n ir.Node) bool {
	if !n.Type().IsString() || len(n.Init()) != 0 {
		return false
	}
	if s, ok := n.(*ir.SliceExpr); ok {
		return s.Op() == ir.OSLICESTR && !s.Bounded() && s.Max == nil && v.text(s.X) && v.bounds(s)
	}
	if x, ok := n.(*ir.Name); ok {
		return v.locals.Has(x)
	}
	return n.Op() == ir.OLITERAL || v.boundField(n)
}

func (v *recordVerifier) textResult(n ir.Node) bool {
	if v.text(n) {
		return true
	}
	c, ok := n.(*ir.ConvExpr)
	return ok && c.Op() == ir.OBYTES2STR && len(c.Init()) == 0 && c.TypeWord == nil && c.SrcRType == nil && c.ElemRType == nil && c.ElemElemRType == nil && v.buffer(c.X)
}

func (v *recordVerifier) copySource(src ir.Node, elem *types.Type) bool {
	return v.buffer(src) && types.Identical(src.Type().Elem(), elem) ||
		types.Identical(elem, types.ByteType) && v.text(src)
}

func recordBuiltin(call *ir.CallExpr) bool {
	return call.Fun == nil && !call.GoDefer && call.DeferAt == nil && len(call.KeepAlive) == 0 &&
		!call.UseBuf && !call.AppendNoAlias && len(call.Args) != 0 && len(call.Init()) == 0
}

// A fresh allocation and a growing append are candidates for projection,
// not evidence that a field owns its backing store. After field splitting
// the ordinary slice checker must prove the dimensions, old loans and
// each transfer before it can retire the previous allocation.
func (v *recordVerifier) acquireBuffer(n ir.Node) bool {
	if !fixedSlice(n.Type()) || len(n.Init()) != 0 {
		return false
	}
	t := n.Type().Elem()
	switch n := n.(type) {
	case *ir.MakeExpr:
		if n.Op() != ir.OMAKESLICE || n.RType != nil && !staticAddr(n.RType, reflectdata.TypeLinksym(t)) {
			return false
		}
		for _, size := range []ir.Node{n.Len, n.Cap} {
			if size != nil && (!size.Type().IsInteger() || !v.value(size, size.Type())) {
				return false
			}
		}
		return n.Len != nil
	case *ir.CallExpr:
		if n.Op() != ir.OAPPEND || !recordBuiltin(n) || n.RType != nil && !staticAddr(n.RType, reflectdata.TypeLinksym(t)) ||
			!types.Identical(n.Type(), n.Args[0].Type()) || !v.buffer(n.Args[0]) {
			return false
		}
		if n.IsDDD {
			return len(n.Args) == 2 && v.copySource(n.Args[1], t)
		}
		for _, arg := range n.Args[1:] {
			if !v.value(arg, t) {
				return false
			}
		}
		return true
	}
	return false
}

// A copy can mutate storage and can fail while evaluating a bound.
// Keep it as a statement or the sole RHS, never a scalar query. The
// caller checks both borrows and all bounds after projection.
func (v *recordVerifier) copyBuffer(n ir.Node) bool {
	e, ok := n.(*ir.BinaryExpr)
	if !ok || e.Op() != ir.OCOPY || len(e.Init()) != 0 || e.Type() != types.Types[types.TINT] ||
		!v.buffer(e.X) || !v.copySource(e.Y, e.X.Type().Elem()) {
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
	if !v.dispatchCall(call) && !v.bufferCall(call) || call.Fun.Type().NumResults() != len(values) {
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
