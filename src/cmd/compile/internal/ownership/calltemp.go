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
	if call.GoDefer || call.DeferAt != nil || len(call.Init()) != 0 {
		return nil
	}
	// In a scalar call that returns an owner, evaluate a nested
	// call before acquiring the result. The argument checks must
	// still follow all calls, including those in later arguments.
	sig := target.Type()
	factory := freshPointerType(sig) && scalarArguments(call, sig)
	if !factory && !plainResults(sig) {
		return nil
	}
	var order operandOrder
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
	if fresh || factory || order.conditional {
		return order.early[:end]
	}
	return nil
}

// new(value) has its own evaluation point. Finish any calls and
// trapping operations inside value before the next argument. A plain
// snapshot can stay in place if no later operation moves past it.
func (o *operandOrder) initializer(init *ir.AssignStmt) bool {
	var inner operandOrder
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
