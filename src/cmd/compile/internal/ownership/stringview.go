// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A string view may change both words of a header. Unlike a relay it
// conveys neither a minimum length nor the right to release storage.
func stringViewType(sig *types.Type, source int) bool {
	return !sig.HasShape() && stringViewSignature(sig, source)
}

// The dictionary of a locally checked shape precedes the first data
// parameter. It is never part of the exported borrowing contract.
func stringViewSignature(sig *types.Type, index int) bool {
	first := 0
	if sig.HasShape() {
		first++
	}
	if sig.Recv() != nil || sig.IsVariadic() || index < first || sig.NumParams() <= index || sig.NumResults() == 0 || sig.NumResults() > 3 {
		return false
	}
	source := sig.Param(index)
	if !source.Type.IsString() || !borrowFormal(source) {
		return false
	}
	// A split can produce one or two views and a status. Every
	// string result has the same source, including on a failed match.
	for i, r := range sig.Results() {
		want := source.Type
		if i > 0 && i == sig.NumResults()-1 {
			want = types.Types[types.TBOOL]
		}
		if r.Sym != nil || !types.Identical(r.Type, want) {
			return false
		}
	}
	for _, p := range sig.Params()[first:] {
		if !viewArgument(p.Type) {
			return false
		}
	}
	return true
}

// Each local header must name one earlier source. An allocation or a
// string computed from multiple inputs ends the path at a local root.
func stringViewParent(x *ir.Name) *ir.Name {
	if x.Class != ir.PAUTO || x.AutoTemp() || x.IsClosureVar() || x.Addrtaken() {
		return nil
	}
	switch as := x.Defn.(type) {
	case *ir.AssignStmt:
		if as.Def && as.X == x && as.Y != nil && len(as.Y.Init()) == 0 {
			return stringSource(as.Y)
		}
	case *ir.AssignListStmt:
		if call := splitSource(as); call != nil && slices.Contains(as.Lhs[:len(as.Lhs)-1], ir.Node(x)) {
			return borrowedStringArg(call)
		}
	}
	return nil
}

// Record the common root of direct, sliced and forwarded returns.
// Other uses must still pass the independent string retention check.
func stringViewSource(fn *ir.Func) int {
	sig := fn.Type()
	if sig.NumResults() == 0 || sig.NumResults() > 3 || !sig.Result(0).Type.IsString() {
		return -1
	}
	var origins viewOrigins
	defs := make(viewDefinitions)
	sliced := false
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.ReturnStmt:
			if len(n.Init()) != 0 || len(n.Results) != fn.Type().NumResults() {
				return true
			}
			for i, v := range n.Results {
				if !sig.Result(i).Type.IsString() {
					continue
				}
				root, ok := defs.origin(fn, v)
				if !ok || root == nil || !origins.add(root) {
					return true
				}
				sliced = sliced || root != v
			}
		case *ir.AssignStmt:
			if n.Op() != ir.OAS {
				return true
			}
			if n.Def {
				defs[n] = true
			}
		case *ir.AssignListStmt:
			if call := splitSource(n); call != nil {
				inner := resultCallInit(n.Rhs[0])
				if !verifiedResultTemps(fn, directTarget(call).Type(), inner, n.Rhs) {
					return true
				}
				defs[n] = true
				for _, dst := range n.Lhs {
					if invalid(dst) {
						return true
					}
				}
				return invalid(call)
			}
			if n.Op() != ir.OAS2 {
				return true
			}
		case *ir.Name:
			if n.Class == ir.PFUNC || ir.IsBlank(n) {
				return false
			}
			if n.Curfn != fn || n.Addrtaken() {
				return true
			}
			if n.Class == ir.PPARAM {
				return false
			}
			if n.Class != ir.PAUTO {
				return true
			}
			return !scalar(n.Type()) && (!n.Type().IsString() || stringViewParent(n) == nil)
		case *ir.CallExpr:
			target := directTarget(n)
			if target == nil || n.GoDefer || len(n.Init()) != 0 || stringViewInput(n) == nil && (n.Type() == nil || !scalar(n.Type())) {
				return true
			}
			if target.Type().HasShape() {
				// A static dictionary address or a checked subdictionary
				// cannot supply string storage. Visit every other operand.
				if !shapeFunction(target.Type()) || len(n.Args) != target.Type().NumParams() ||
					!(&checker{fn: fn}).dictionaryArg(n, target, n.Args[0]) {
					return true
				}
				return ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
					return child != n.Args[0] && invalid(child)
				})
			}
		case *ir.RangeStmt:
			if !n.X.Type().IsString() {
				return true
			}
		default:
			switch n.Op() {
			case ir.OIF, ir.OBLOCK, ir.OLITERAL, ir.OLEN, ir.OSLICESTR, ir.OINDEX,
				ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OANDAND, ir.OOROR, ir.ONOT, ir.OADD, ir.OSUB,
				ir.ODCL, ir.OASOP:
			default:
				return true
			}
		}
		return ir.DoChildren(n, invalid)
	}
	for _, stmt := range fn.Body {
		if invalid(stmt) {
			return -1
		}
	}
	if sliced {
		if i, x := origins.parameter(fn); x != nil && !ir.Reassigned(x) && stringViewSignature(sig, i) {
			return i
		}
	}
	return -1
}

// The result itself is the only allowed escape. All other uses remain
// subject to ordinary argument retention and snapshot checks.
func stringViewReturn(x *ir.Name, result, parent ir.Node) bool {
	ret, ok := parent.(*ir.ReturnStmt)
	return ok && slices.Contains(ret.Results, result) && x.Curfn != nil &&
		typecheck.Target.OwnershipSummaries[x.Curfn].Result == stringViewResult && viewParameter(x.Curfn) == stableViewSource(x.Curfn, x)
}

// stringViewInput returns the expression that supplies the storage for
// all string results of a checked view call.
func stringViewInput(call *ir.CallExpr) ir.Node {
	if call.GoDefer || call.DeferAt != nil {
		return nil
	}
	return viewInput(call, stringViewResult)
}

func borrowedStringArg(call *ir.CallExpr) *ir.Name {
	if input := stringViewInput(call); input != nil {
		x, _ := input.(*ir.Name)
		return x
	}
	return stringRelay(call)
}

// splitSource recognizes a short declaration whose strings are all
// fresh bindings. The ordinary multiple-result check verifies the
// temporary tuple, its types and its evaluation point.
func splitSource(as *ir.AssignListStmt) *ir.CallExpr {
	if as == nil || !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
		return nil
	}
	inner := resultCallInit(as.Rhs[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
		return nil
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || stringViewInput(call) == nil || directTarget(call).Type().NumResults() != len(as.Lhs) {
		return nil
	}
	for _, dst := range as.Lhs[:len(as.Lhs)-1] {
		if ir.IsBlank(dst) {
			continue
		}
		x, ok := dst.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.IsClosureVar() || x.AutoTemp() || !x.Type().IsString() || x.Defn != as {
			return nil
		}
	}
	return call
}
