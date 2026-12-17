// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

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
		if len(arg.Init()) != 0 || arg.(*ir.UnaryExpr).X.Op() != ir.OTYPE {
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

// Expose potentially failing initializers to the ordinary statement
// guards. The sole argument of a direct call has no sibling evaluation
// to cross. Stop at the first competing effect, including a condition
// or an executable initializer on the containing statement.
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
	var staged ir.Nodes
	for directTarget(v) != nil {
		call := v.(*ir.CallExpr)
		if len(call.Args) != 1 || call.GoDefer || call.DeferAt != nil || len(call.Init()) != 0 || !plainResults(call.Fun.Type()) {
			break
		}
		init := newInitializer(fn, call.Args[0])
		if init == nil || directTarget(init.Y) == nil && !implicitFault(init) {
			break
		}
		v = init.Y
		as := ir.NewAssignStmt(v.Pos(), nil, v)
		init.Y = bindOwnerSlot(fn, as, v.Type())
		staged = append(staged, typecheck.Stmt(as))
	}
	if len(staged) == 0 {
		return nil
	}
	slices.Reverse(staged)
	return append(staged, stmt)
}
