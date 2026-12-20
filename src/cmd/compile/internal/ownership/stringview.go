// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"slices"
)

// A string view may change both words of a header. Unlike a relay it
// conveys neither a minimum length nor the right to release storage.
func stringViewType(sig *types.Type) bool {
	return !sig.HasShape() && stringViewSignature(sig, 0)
}

// The dictionary of a locally checked shape precedes the first data
// parameter. It is never part of the exported borrowing contract.
func stringViewSignature(sig *types.Type, first int) bool {
	if sig.Recv() != nil || sig.IsVariadic() || sig.NumParams() <= first || sig.NumResults() == 0 || sig.NumResults() > 3 {
		return false
	}
	source := sig.Param(first)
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
	for _, p := range sig.Params()[first+1:] {
		if !viewArgument(p.Type) {
			return false
		}
	}
	return true
}

// Every result must borrow the original first argument. Computing the
// bounds can involve scalar locals, range loops and predicates. The
// string effect pass checks that no other use retains the first argument.
func returnsStringView(fn *ir.Func) bool {
	first, ok := fn.Type().Param(firstDataParam(fn)).Nname.(*ir.Name)
	if !ok || first == nil || first.Class != ir.PPARAM || first.Curfn != fn || first.Addrtaken() || ir.Reassigned(first) {
		return false
	}
	sliced := false
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.ReturnStmt:
			if len(n.Init()) != 0 || len(n.Results) != fn.Type().NumResults() {
				return true
			}
			for i, v := range n.Results {
				if !fn.Type().Result(i).Type.IsString() || v == first {
					continue
				}
				switch v := v.(type) {
				case *ir.SliceExpr:
					if v.Op() != ir.OSLICESTR || v.X != first {
						return true
					}
				case *ir.CallExpr:
					if stringViewInput(v) != first {
						return true
					}
				default:
					return true
				}
				sliced = true
			}
		case *ir.Name:
			if n.Class == ir.PFUNC || ir.IsBlank(n) {
				return false
			}
			return n.Curfn != fn || n.Addrtaken() || n.Class != ir.PPARAM && (n.Class != ir.PAUTO || !scalar(n.Type()))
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
				ir.ODCL, ir.OAS, ir.OAS2, ir.OASOP:
			default:
				return true
			}
		}
		return ir.DoChildren(n, invalid)
	}
	for _, stmt := range fn.Body {
		if invalid(stmt) {
			return false
		}
	}
	return sliced
}

// The result itself is the only allowed escape. All other uses remain
// subject to ordinary argument retention and snapshot checks.
func stringViewReturn(x *ir.Name, result, parent ir.Node) bool {
	ret, ok := parent.(*ir.ReturnStmt)
	return ok && slices.Contains(ret.Results, result) && x.Class == ir.PPARAM &&
		typecheck.Target.OwnershipSummaries[x.Curfn].Result == stringViewResult && x.Curfn.Type().Param(firstDataParam(x.Curfn)).Nname == x
}

// stringViewInput returns the expression that supplies the storage for
// all string results of a checked view call.
func stringViewInput(call *ir.CallExpr) ir.Node {
	fn := directTarget(call)
	if fn == nil || len(call.Init()) != 0 || call.GoDefer || call.DeferAt != nil ||
		typecheck.Target.OwnershipSummaries[fn].Result != stringViewResult {
		return nil
	}
	i := firstDataParam(fn)
	if len(call.Args) <= i || len(call.Args) != fn.Type().NumParams() {
		return nil
	}
	return call.Args[i]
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
