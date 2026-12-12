// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A scalar value method copies its receiver and arguments and cannot return
// an alias to the caller. Its body still undergoes the ordinary ownership pass.
func scalarMethod(fn *ir.Func) bool {
	t := fn.Type()
	recv := t.Recv()
	if recv == nil || !scalar(recv.Type) || recv.Type.Sym() == nil || recv.Type.IsFullyInstantiated() ||
		t.HasShape() || t.IsVariadic() || t.NumResults() > 1 || fn.Wrapper() || fn.ABIWrapper() {
		return false
	}
	for _, f := range t.ParamsResults() {
		if !scalar(f.Type) {
			return false
		}
	}
	return true
}

func (c *checker) methodCall(call *ir.CallExpr, sel *ir.SelectorExpr, deferred bool) {
	// Type checking rewrites x.M(a) to T.M(x, a). A method expression
	// on *T or on an embedding type can point to the same declaration
	// but require a different wrapper entry point.
	name := ir.MethodExprName(sel)
	if name == nil || name.Func == nil || !scalarMethod(name.Func) ||
		!types.Identical(sel.X.Type(), name.Func.Type().Recv().Type) ||
		!c.functions[name.Func] && !name.Sym().Pkg.Direct ||
		len(call.Args) != 1+name.Func.Type().NumParams() || deferred {
		reject(call, "method call requires a direct checked scalar value receiver")
		return
	}
	if ir.Any(call.Args[0], func(n ir.Node) bool {
		deref, ok := n.(*ir.StarExpr)
		return ok && deref.Implicit()
	}) {
		reject(call, "implicit pointer dereference for a value method is unsupported")
		return
	}
	for _, a := range call.Args {
		c.value(a)
	}
}
