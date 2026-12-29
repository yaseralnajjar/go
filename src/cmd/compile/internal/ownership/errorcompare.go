// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// The checked errors.Is implementation is valid only for message
// constructors without matching or traversal hooks. Its payload is a
// single string, so there are no promoted methods to consider.
func customMatch(t *types.Type) bool {
	for _, m := range t.Methods() {
		if m.Sym.Name == "Is" || m.Sym.Name == "Unwrap" {
			return true
		}
	}
	return false
}

func comparisonSignature(t *types.Type) bool {
	return t.Recv() == nil && !t.HasShape() && !t.IsVariadic() &&
		t.NumParams() == 2 && t.Param(0).Type == types.ErrorType && t.Param(1).Type == types.ErrorType &&
		t.NumResults() == 1 && t.Result(0).Type == types.Types[types.TBOOL]
}

// Verify the body, independently of package and function name. Preserve
// calls with any other behavior for the ordinary ownership checks.
func errorComparison(fn *ir.Func) bool {
	if !comparisonSignature(fn.Type()) || !concreteBody(fn) || fn.Pragma&^ir.Noinline != 0 ||
		fn.Sym().Linkname != "" || len(fn.Body) != 1 {
		return false
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return false
	}
	expr, ok := ret.Results[0].(*ir.BinaryExpr)
	return ok && expr.Op() == ir.OEQ && len(expr.Init()) == 0 && expr.X == fn.Type().Param(0).Nname && expr.Y == fn.Type().Param(1).Nname
}

// Only errors.Is can match a different identity. Record the extra
// targets on the exact comparison node so ordinary equality (including
// helpers that return a == b) stays symmetric.
type errorMatches map[*ir.BinaryExpr][]string

// Expose comparisons to the same presence and identity checks as ==.
// Never discard argument evaluations, including on rejected paths.
func lowerComparisons(fn *ir.Func, matches errorMatches) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		ir.EditChildren(n, edit)
		target := directTarget(n)
		if target == nil || typecheck.Target.OwnershipSummaries[target].Result != comparisonResult {
			return n
		}
		call := n.(*ir.CallExpr)
		if !directErrorCall(call) || len(call.Args) != 2 || call.Args[0].Type() != types.ErrorType || call.Args[1].Type() != types.ErrorType {
			return n
		}
		a, b := call.Args[0], call.Args[1]
		if ir.IsNil(a) && ir.IsNil(b) && len(a.Init()) == 0 && len(b.Init()) == 0 {
			return typecheck.Conv(ir.NewBool(n.Pos(), true), n.Type())
		}
		test := ir.NewBinaryExpr(n.Pos(), ir.OEQ, a, b)
		// Both arguments have the exact error type. Keep the declared
		// bool result so a conversion cannot hide the proof from a guard.
		test.SetType(n.Type())
		test.SetTypecheck(1)
		if target.Sym().Pkg.Path == "errors" && target.Sym().Name == "Is" {
			// Preserve the distinction even for a dynamic target.
			// Its matching rules need not be ordinary equality.
			matches[test] = errnoMatches(test)
		}
		return test
	}
	for i, s := range fn.Body {
		fn.Body[i] = edit(s)
	}
	ir.Any(fn, func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && typecheck.Target.OwnershipSummaries[x.Func].Result == comparisonResult {
			reject(x, "error comparison requires a direct call")
			return true
		}
		return false
	})
}
