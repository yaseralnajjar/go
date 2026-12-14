// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A method may borrow its receiver and arguments for the call. Keep
// results scalar so no borrow can follow a receiver out of the frame.
func supportedMethod(fn *ir.Func) bool {
	t := fn.Type()
	recv := t.Recv()
	if recv == nil || t.HasShape() || t.IsVariadic() || fn.Wrapper() || fn.ABIWrapper() {
		return false
	}
	base := recv.Type
	if pointer(base) {
		base = base.Elem()
	} else if !plain(base) {
		return false
	}
	if base.Sym() == nil || base.IsFullyInstantiated() {
		return false
	}
	for _, f := range t.Params() {
		if !scalar(f.Type) && !pointer(f.Type) && !view(f.Type) {
			return false
		}
	}
	return scalarResults(t)
}

func (c *checker) methodTarget(call *ir.CallExpr, sel *ir.SelectorExpr, deferred bool) *ir.Func {
	// Type checking rewrites x.M(a) to T.M(x, a). A method expression
	// on *T or on an embedding type can point to the same declaration
	// but require a different wrapper entry point.
	name := ir.MethodExprName(sel)
	if name == nil || name.Func == nil || !supportedMethod(name.Func) ||
		!types.Identical(sel.X.Type(), name.Func.Type().Recv().Type) ||
		!c.functions[name.Func] && !name.Sym().Pkg.Direct ||
		len(call.Args) != 1+name.Func.Type().NumParams() || deferred {
		reject(call, "method call requires a direct checked value or pointer receiver")
		return nil
	}
	if ir.Any(call.Args[0], func(n ir.Node) bool {
		deref, ok := n.(*ir.StarExpr)
		return ok && deref.Implicit()
	}) {
		reject(call, "implicit pointer dereference for a value method is unsupported")
		return nil
	}
	return name.Func
}
