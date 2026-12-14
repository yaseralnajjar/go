// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A string view may change both words of a header. Unlike a relay it
// conveys neither a minimum length nor the right to release storage.
func stringViewType(sig *types.Type) bool {
	if !freshStringType(sig) || sig.HasShape() || sig.NumParams() == 0 ||
		!borrowFormal(sig.Param(0)) || !types.Identical(sig.Param(0).Type, sig.Result(0).Type) {
		return false
	}
	for _, p := range sig.Params()[1:] {
		if !copyValue(p.Type) {
			return false
		}
	}
	return true
}

// Infer a view when every return chooses the first parameter or a
// substring of it. The body may inspect the arguments, but cannot save
// them, rebind them, or pass them elsewhere. Bounds and panics are still
// checked by the ordinary ownership pass.
func recordStringView(pkg *ir.Package, fn *ir.Func) {
	if !concreteBody(fn) || fn.Sym().Linkname != "" || !stringViewType(fn.Type()) {
		return
	}
	first, ok := fn.Type().Param(0).Nname.(*ir.Name)
	if !ok || first == nil || first.Class != ir.PPARAM || first.Curfn != fn || first.Addrtaken() {
		return
	}
	sliced := false
	invalid := func(n ir.Node) bool {
		if len(n.Init()) != 0 {
			return true
		}
		switch n.Op() {
		case ir.ORETURN:
			r := n.(*ir.ReturnStmt)
			if len(r.Results) != 1 {
				return true
			}
			if r.Results[0] == first {
				return false
			}
			s, ok := r.Results[0].(*ir.SliceExpr)
			if !ok || s.Op() != ir.OSLICESTR || s.X != first {
				return true
			}
			sliced = true
		case ir.OIF, ir.OBLOCK, ir.OLITERAL, ir.OLEN, ir.OSLICESTR, ir.OINDEX,
			ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OANDAND, ir.OOROR, ir.ONOT, ir.OADD, ir.OSUB:
		case ir.ONAME:
			x := n.(*ir.Name)
			return x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken()
		default:
			return true
		}
		return false
	}
	for _, stmt := range fn.Body {
		if ir.Any(stmt, invalid) {
			return
		}
	}
	if sliced {
		saveSummary(pkg, fn, ir.OwnershipSummary{Result: stringViewResult})
	}
}

func stringViewCall(call *ir.CallExpr) bool {
	fn := directTarget(call)
	return fn != nil && len(call.Init()) == 0 && !call.GoDefer && len(call.Args) > 0 &&
		typecheck.Target.OwnershipSummaries[fn].Result == stringViewResult
}

func borrowedStringArg(call *ir.CallExpr) *ir.Name {
	if stringViewCall(call) {
		x, _ := call.Args[0].(*ir.Name)
		return x
	}
	return stringRelay(call)
}
