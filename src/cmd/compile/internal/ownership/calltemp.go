// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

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

// Finish each child before its parent and each argument before its
// next sibling. If an assignment fails, no later operand has run.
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
	if !slices.ContainsFunc(call.Args, func(a ir.Node) bool {
		return a.Op() == ir.ONEW || a.Op() == ir.OADDR && len(a.Init()) != 0
	}) {
		return nil
	}

	var slots []*ir.Node
	var fresh bool
	end := 0
	for i, arg := range call.Args {
		if init := newInitializer(fn, arg); init != nil {
			fresh = true
			slots = append(slots, &init.Y)
			if directTarget(init.Y) != nil || implicitFault(init) {
				end = len(slots)
			} else if _, calls := valueCalls(init); len(calls) != 0 {
				end = len(slots)
			}
			continue
		}
		if zeroCallTemp(arg) {
			fresh = true
			continue
		}
		start := len(slots)
		if !collectArgCalls(&call.Args[i], &slots) {
			break
		}
		if len(slots) != start {
			end = len(slots)
		}
	}
	if !fresh {
		return nil
	}
	return slots[:end]
}

// For ordinary arguments, isolate only the calls. In particular
// f(*p+step(p), new(next(p))) still loads *p after both calls.
// The operand checker independently verifies every pointer access.
func collectArgCalls(slot *ir.Node, calls *[]*ir.Node) bool {
	v := *slot
	if len(v.Init()) != 0 {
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
		*calls = append(*calls, slot)
		return true
	}
	return scalar(v.Type()) && eagerOperands(v, func(child *ir.Node) bool {
		return collectArgCalls(child, calls)
	})
}
