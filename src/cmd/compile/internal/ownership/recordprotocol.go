// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Methods that choose a protocol using the concrete type of an
// interface need their caller's field and argument bindings together.
// Expose the entire structured frame before specializing nested calls.
// No method body or assertion result is trusted across packages.
func protocolMethod(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() == nil || !recordReceiver(sig.Recv().Type) || sig.HasShape() || sig.IsVariadic() || fn.Wrapper() || fn.ABIWrapper() ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) || sig.NumResults() == 0 || !scalarResults(sig) && !errorSignature(sig) {
		return false
	}
	for _, p := range sig.Params() {
		if !scalar(p.Type) && !p.Type.IsString() && !interfaceParameterType(p.Type) {
			return false
		}
	}
	for _, field := range sig.Recv().Type.Elem().Fields() {
		if interfaceParameterType(field.Type) {
			return true
		}
	}
	return false
}

func testsProtocol(fn *ir.Func) bool {
	return ir.Any(fn, func(n ir.Node) bool {
		t, ok := n.(*ir.TypeAssertExpr)
		return ok && t.Op() == ir.ODOTTYPE2 && t.Type().IsInterface()
	})
}

func protocolBindings(caller, frame *ir.Func, call *ir.CallExpr) map[*ir.Name]*ir.Name {
	if !directErrorCall(call) || len(call.Fun.Init()) != 0 || call.RType != nil || len(call.Args) == 0 || frame.Type().NumParams() != len(call.Args) || !frameParameters(frame) {
		return nil
	}
	recv := frame.Type().Param(0).Nname.(*ir.Name)
	x, ok := call.Args[0].(*ir.Name)
	if !ok || !sourceName(caller, x) || x.Addrtaken() || x.Class != ir.PAUTO || ir.Reassigned(x) ||
		!types.IdenticalStrict(x.Type(), recv.Type()) || ir.Reassigned(recv) {
		return nil
	}
	for i, a := range call.Args[1:] {
		if !types.IdenticalStrict(a.Type(), frame.Type().Param(i+1).Type) {
			return nil
		}
	}
	return map[*ir.Name]*ir.Name{recv: x}
}

// Handle scalar fields, error sentinels and a final call on the way
// out of a protocol frame. Do not sequence a field read before a call
// that could mutate it. The normal checks still apply in the caller.
func protocolResult(fn *ir.Func, results ir.Nodes, i int) bool {
	switch v := results[i].(type) {
	case *ir.Name:
		return v.Class == ir.PEXTERN && v.Type() == types.ErrorType
	case *ir.SelectorExpr:
		return v.Op() == ir.ODOTPTR && v.X == fn.Type().Param(0).Nname && v.Selection != nil && v.Prealloc == nil && results[len(results)-1].Op() != ir.OCALLFUNC
	case *ir.CallExpr:
		return i == len(results)-1 && v.Op() == ir.OCALLFUNC && (scalar(v.Type()) || v.Type() == types.ErrorType)
	}
	return false
}
