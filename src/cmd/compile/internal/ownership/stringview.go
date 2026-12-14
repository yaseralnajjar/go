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
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || sig.NumParams() == 0 || sig.NumResults() == 0 || sig.NumResults() > 3 || !sig.Result(0).Type.IsString() ||
		!borrowFormal(sig.Param(0)) || !types.Identical(sig.Param(0).Type, sig.Result(0).Type) {
		return false
	}
	// A split can produce one or two views and a status. Every
	// string result has the same source, including on a failed match.
	for i, r := range sig.Results() {
		want := sig.Param(0).Type
		if i > 0 && i == sig.NumResults()-1 {
			want = types.Types[types.TBOOL]
		}
		if r.Sym != nil || !types.Identical(r.Type, want) {
			return false
		}
	}
	for _, p := range sig.Params()[1:] {
		if !copyValue(p.Type) {
			return false
		}
	}
	return true
}

// Prove borrowed results bottom up. A wrapper may forward a view, but
// two recursive functions cannot establish each other's provenance.
func recordStringViews(pkg *ir.Package, funcs []*ir.Func) {
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if concreteBody(fn) && fn.Sym().Linkname == "" && stringViewType(fn.Type()) && returnsStringView(fn) {
				saveSummary(pkg, fn, ir.OwnershipSummary{Result: stringViewResult})
			}
		}
	})
}

// Every result must borrow the original first argument. Computing the
// bounds can involve scalar locals, range loops and predicates. The
// string effect pass checks that no other use retains the first argument.
func returnsStringView(fn *ir.Func) bool {
	first, ok := fn.Type().Param(0).Nname.(*ir.Name)
	if !ok || first == nil || first.Class != ir.PPARAM || first.Curfn != fn || first.Addrtaken() || ir.Reassigned(first) {
		return false
	}
	sliced := false
	invalid := func(n ir.Node) bool {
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
					if !stringViewCall(v) || v.Args[0] != first {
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
			return directTarget(n) == nil || n.GoDefer || len(n.Init()) != 0 || !stringViewCall(n) && (n.Type() == nil || !scalar(n.Type()))
		case *ir.RangeStmt:
			return !n.X.Type().IsString()
		default:
			switch n.Op() {
			case ir.OIF, ir.OBLOCK, ir.OLITERAL, ir.OLEN, ir.OSLICESTR, ir.OINDEX,
				ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OANDAND, ir.OOROR, ir.ONOT, ir.OADD, ir.OSUB,
				ir.ODCL, ir.OAS, ir.OAS2, ir.OASOP:
			default:
				return true
			}
		}
		return false
	}
	for _, stmt := range fn.Body {
		if ir.Any(stmt, invalid) {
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
		typecheck.Target.OwnershipSummaries[x.Curfn].Result == stringViewResult && x.Curfn.Type().Param(0).Nname == x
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
	if !ok || !stringViewCall(call) || directTarget(call).Type().NumResults() != len(as.Lhs) {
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
