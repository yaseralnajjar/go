// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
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
	if sig.Recv() != nil || sig.IsVariadic() || index < first || sig.NumParams() <= index || sig.NumResults() == 0 {
		return false
	}
	source := sig.Param(index)
	if !source.Type.IsString() || !borrowFormal(source) {
		return false
	}
	// A split may end with a status. Every other result must borrow
	// the same input. Named outputs require explicit returns in the
	// checked body and cannot act as mutable slots for these loans.
	for i, r := range sig.Results() {
		if i > 0 && i == sig.NumResults()-1 && r.Type == types.Types[types.TBOOL] {
			continue
		}
		if sig.NumResults() == 1 && r.Sym != nil || !types.Identical(r.Type, source.Type) {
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
		if call := splitSource(as); call != nil && x.Type().IsString() && slices.Contains(as.Lhs, ir.Node(x)) {
			return borrowedStringArg(call)
		}
	}
	return nil
}

// Record the common root of direct, sliced and forwarded returns.
// Other uses must still pass the independent string retention check.
func stringViewSource(fn *ir.Func) int {
	sig := fn.Type()
	if sig.NumResults() == 0 || !sig.Result(0).Type.IsString() ||
		typecheck.Target.OwnershipSummaries[fn].ErrorResult || !explicitHeaderResults(fn, sig.Results(), (*types.Type).IsString) {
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
				if emptyView(v) {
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
			if !n.X.Type().IsString() && !n.X.Type().IsInteger() {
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
	if sliced || sig.NumResults() > 1 && origins.root != nil {
		if i, x := origins.parameter(fn); x != nil && !ir.Reassigned(x) && stringViewSignature(sig, i) {
			return i
		}
	}
	return -1
}

// A literal empty field carries no storage and is valid on any path.
// An expression computing an empty string still needs its own proof.
func emptyView(v ir.Node) bool {
	return len(v.Init()) == 0 && ir.IsConst(v, constant.String) && ir.StringVal(v) == ""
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
	for i, dst := range as.Lhs {
		if ir.IsBlank(dst) || !directTarget(call).Type().Result(i).Type.IsString() {
			continue
		}
		x, ok := dst.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.IsClosureVar() || x.AutoTemp() || !x.Type().IsString() || x.Defn != as {
			return nil
		}
	}
	return call
}

// A string view cannot be longer than its source. Require a chain
// of unchanged headers. Two siblings can share storage but neither
// length bounds the other.
func (c *checker) stringWindow(n *ir.SliceExpr, base *ir.Name) bool {
	if n.Op() != ir.OSLICESTR || n.Max != nil || len(n.Init()) != 0 || base.Addrtaken() || base.IsClosureVar() || c.stringRoots[base] == nil || ir.Reassigned(base) {
		return false
	}
	endpoint := n.Low
	if endpoint == nil || integerLiteral(endpoint, 0) {
		endpoint = n.High
	} else if n.High != nil {
		return false
	}
	length, ok := endpoint.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN || len(length.Init()) != 0 {
		return false
	}
	x, _ := length.X.(*ir.Name)
	if c.stringRoots[x] != c.stringRoots[base] {
		return false
	}
	for x != nil && x != base {
		if x.Curfn != c.fn || x.Addrtaken() || x.IsClosureVar() || ir.Reassigned(x) {
			return false
		}
		x = stringViewParent(x)
	}
	return x == base
}
