// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// zeroCallTemp recognizes new(T) for the same element types as new(value).
func zeroCallTemp(v ir.Node) bool {
	return v.Op() == ir.ONEW && len(v.Init()) == 0 && v.(*ir.UnaryExpr).X.Op() == ir.OTYPE &&
		pointer(v.Type()) && plainResult(v.Type().Elem())
}

// A fresh pointer to a plain value cannot alias any other argument.
// Its initializer can still use existing owners. Check it in place so
// short-circuit evaluation and the order of calls remain Go's own.
func (c *checker) temporaryPointer(call *ir.CallExpr, fn *ir.Func, i int, arg ir.Node) bool {
	if arg.Op() != ir.ONEW && arg.Op() != ir.OADDR && arg.Op() != ir.OPTRLIT {
		return false
	}
	if call.GoDefer || call.DeferAt != nil || staticTarget(call) != fn || !plainResults(fn.Type()) ||
		!plainResult(arg.Type().Elem()) {
		return false
	}
	storage := arg
	switch arg.Op() {
	case ir.ONEW:
		if !zeroCallTemp(arg) {
			return false
		}
	case ir.OADDR:
		init := newInitializer(c.fn, arg)
		if init == nil || arg.(*ir.AddrExpr).Prealloc != nil {
			return false
		}
		c.copyOperand(init.Y)
		storage = init.X
	case ir.OPTRLIT:
		lit := literalInitializer(arg)
		if lit == nil {
			return false
		}
		c.literalElements(lit)
	}
	pkg := typecheck.Target
	pkg.OwnershipCallTemps = append(pkg.OwnershipCallTemps, ir.OwnershipCallTemp{
		Call: call, Target: fn, Index: i, Arg: arg, Storage: storage,
	})
	return true
}

// Escape analysis records the allocation on new(T) and &T{...}, but
// on the initialized local itself for new(value). Require a positive
// stack proof for the original argument even on an exceptional exit.
func checkCallTemps(pkg *ir.Package) {
	for _, t := range pkg.OwnershipCallTemps {
		if !validCallTemp(t) {
			reject(t.Arg, "temporary pointer requires a non-escaping argument to the original call")
		}
	}
	pkg.OwnershipCallTemps = nil
}

func validCallTemp(t ir.OwnershipCallTemp) bool {
	call := t.Call
	if call.GoDefer || call.DeferAt != nil || staticTarget(call) != t.Target ||
		t.Index < 0 || t.Index >= len(call.Args) || call.Args[t.Index] != t.Arg || t.Storage.Esc() != ir.EscNone {
		return false
	}
	switch arg := t.Arg.(type) {
	case *ir.UnaryExpr:
		return arg.Op() == ir.ONEW && t.Storage == arg
	case *ir.AddrExpr:
		return arg.Prealloc == nil && (arg.Op() == ir.OPTRLIT && t.Storage == arg ||
			arg.Op() == ir.OADDR && t.Storage == arg.X)
	}
	return false
}

// Expose potentially failing arguments to the ordinary statement
// guards. Only whole statements with a direct call have an unconditional
// evaluation point before the call and after all preceding effects.
func stageCallTemps(fn *ir.Func, stmt ir.Node) ir.Nodes {
	v := stmt
	if slot := valueOperand(stmt); slot != nil {
		v = *slot
	}
	if directTarget(v) == nil {
		return nil
	}
	for _, init := range stmt.Init() {
		if init.Op() != ir.ODCL || len(init.Init()) != 0 {
			return nil
		}
	}
	staged := stageTempOperands(fn, v, nil)
	if len(staged) == 0 {
		return nil
	}
	return append(staged, stmt)
}

// Finish each child before its parent. A failure skips all remaining
// operations, including the call that would consume the arguments.
func stageTempOperands(fn *ir.Func, v ir.Node, staged ir.Nodes) ir.Nodes {
	for _, slot := range tempOperands(fn, v) {
		rhs := *slot
		staged = stageTempOperands(fn, rhs, staged)
		as := ir.NewAssignStmt(rhs.Pos(), nil, rhs)
		*slot = bindOwnerSlot(fn, as, rhs.Type())
		staged = append(staged, typecheck.Stmt(as))
	}
	return staged
}

// Match walk's evaluation order. A new(value) initializer runs when
// walk visits the argument, even if value is just a load. In
// f(new(*p), new(next(p))) the first value must be saved before next
// changes *p. Ordinary names, on the other hand, stay at the call.
//
// Collect the prefix through the last call or fault. Never stage across
// an argument whose effects we cannot reproduce at this point.
func tempOperands(fn *ir.Func, v ir.Node) []*ir.Node {
	target := directTarget(v)
	if target == nil {
		return nil
	}
	call := v.(*ir.CallExpr)
	if call.GoDefer || call.DeferAt != nil || len(call.Init()) != 0 || !plainResults(target.Type()) {
		return nil
	}
	var order argumentOrder
	var fresh bool
	end := 0
	for i, arg := range call.Args {
		if init := newInitializer(fn, arg); init != nil {
			fresh = true
			if order.initializer(init) {
				end = len(order.early)
			}
			continue
		}
		if zeroCallTemp(arg) {
			fresh = true
			continue
		}
		start := len(order.early)
		if !order.collect(&call.Args[i]) {
			// A later effect might change any ordinary operand.
			// Keep only the previously verified eager prefix.
			order.late = nil
			break
		}
		if len(order.early) != start {
			end = len(order.early)
		}
	}
	if len(order.late) != 0 {
		return append(order.early, order.late...)
	}
	if fresh {
		return order.early[:end]
	}
	return nil
}

// Go orders calls and argument initializers before ordinary arithmetic
// and indexing. For f(42 / *p, new(step(p))) even the zero check must
// see the value left by step. Keep the IR untouched until the order is
// known, so a barrier can discard an incomplete plan.
type argumentOrder struct {
	early, late []*ir.Node
}

// new(value) has its own evaluation point. Finish any calls and
// trapping operations inside value before the next argument. A plain
// snapshot can stay in place if no later operation moves past it.
func (o *argumentOrder) initializer(init *ir.AssignStmt) bool {
	var inner argumentOrder
	if inner.collect(&init.Y) && (len(inner.early) != 0 || len(inner.late) != 0) {
		o.early = append(o.early, inner.early...)
		o.early = append(o.early, inner.late...)
		if o.early[len(o.early)-1] != &init.Y {
			o.early = append(o.early, &init.Y)
		}
		return true
	}
	o.early = append(o.early, &init.Y)
	if implicitFault(init) {
		return true
	}
	_, calls := valueCalls(init)
	return len(calls) != 0
}

// Reuse the statement guards for each potentially trapping operation.
// A divisor, count or index that the guard cannot safely repeat needs
// its own snapshot unless a child operation already produced one.
func (o *argumentOrder) guard(slot, operand *ir.Node) {
	if directTarget(*operand) == nil && !stableOffset(*operand) &&
		(len(o.late) == 0 || o.late[len(o.late)-1] != operand) {
		o.late = append(o.late, operand)
	}
	o.late = append(o.late, slot)
}

func (o *argumentOrder) collect(slot *ir.Node) bool {
	v := *slot
	if v == nil || v.Type() == nil || len(v.Init()) != 0 {
		return false
	}
	switch v.Op() {
	case ir.ONAME, ir.OLITERAL, ir.ONIL:
		return true
	case ir.OADDR:
		return v.(*ir.AddrExpr).X.Op() == ir.ONAME
	case ir.ODEREF:
		x := v.(*ir.StarExpr).X
		return scalar(v.Type()) && x.Op() == ir.ONAME && pointer(x.Type())
	case ir.OCALLFUNC:
		c := v.(*ir.CallExpr)
		if directTarget(c) == nil || c.GoDefer || c.DeferAt != nil || !plainResult(c.Type()) {
			return false
		}
		o.early = append(o.early, slot)
		return true
	case ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH:
		n := v.(*ir.BinaryExpr)
		if !n.X.Type().IsInteger() || !o.collect(&n.X) || !o.collect(&n.Y) {
			return false
		}
		if n.Y.Op() != ir.OLITERAL && (n.Op() == ir.ODIV || n.Op() == ir.OMOD || n.Y.Type().IsSigned()) {
			o.guard(slot, &n.Y)
		}
		return true
	case ir.OINDEX:
		n := v.(*ir.IndexExpr)
		if !scalar(v.Type()) || n.RType != nil || len(n.X.Init()) != 0 {
			return false
		}
		base := n.X
		if deref, ok := base.(*ir.StarExpr); ok && deref.Op() == ir.ODEREF && base.Type().IsArray() {
			base = deref.X
		}
		if base.Op() != ir.ONAME || !(n.X.Type().IsArray() || view(n.X.Type()) || n.X.Type().IsString()) || !o.collect(&n.Index) {
			return false
		}
		if n.X.Type().IsArray() && n.Index.Op() == ir.OLITERAL {
			return true // typechecked constant subscript
		}
		o.guard(slot, &n.Index)
		return true
	}
	return scalar(v.Type()) && eagerOperands(v, o.collect)
}
