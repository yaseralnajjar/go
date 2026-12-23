// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A socket address returned by the kernel is a closed sum. The family
// selects the concrete type and zero means nil. It is important that
// a caller cannot construct the representation, compare payload bytes
// for pointer equality, or observe two independently materialized copies.
func socketResult(sig *types.Type) bool {
	if sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || sig.NumResults() < 2 {
		return false
	}
	prefix := errorPrefix(sig.Results(), false)
	if len(prefix) == 0 {
		return false
	}
	t := prefix[len(prefix)-1].Type
	return t.IsInterface() && t.Sym() != nil && t.Sym().Pkg != nil && t.Sym().Pkg.Path == "syscall" && t.Sym().Name == "Sockaddr" &&
		plainPrefix(prefix[:len(prefix)-1])
}

// Lower complete tuples before inferring the ordinary error convention.
// The interface can cross package boundaries through direct forwarding
// functions. No method, function value or unchecked producer gets this ABI.
func lowerSocketResults(pkg *ir.Package) {
	changed := make(map[*ir.Func]bool)
	for _, fn := range pkg.Funcs {
		if socketResult(fn.Type()) && fn.Sym().Pkg == types.LocalPkg && fn.Sym().Linkname == "" && !fn.IsClosure() && !fn.Wrapper() {
			changed[fn] = true
		}
	}
	for fn, fact := range pkg.OwnershipSummaries {
		if fact.ErrorResult && socketResult(fn.Type()) {
			changed[fn] = true
		}
	}
	if len(changed) == 0 {
		return
	}
	raw := types.NewArray(types.Types[types.TUINT8], 112)
	for fn := range changed {
		i := fn.Type().NumResults() - 2
		if fn.Sym().Pkg == types.LocalPkg && (fn.Type().Result(i).Sym != nil || fn.Type().Result(i+1).Sym != nil) {
			reject(fn, "named socket address results are unsupported")
			return
		}
		replaceResultTypes(fn, 2, raw, types.ErrorType)
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { lowerSocketBindings(fn, changed, raw) })
		if base.Errors() != 0 {
			return
		}
	}
}

func lowerSocketBindings(fn *ir.Func, changed map[*ir.Func]bool, raw *types.Type) {
	locals := make(ir.NameSet)
	calls := make(map[*ir.CallExpr]bool)
	ir.VisitList(fn.Body, func(n ir.Node) {
		var values, dst ir.Nodes
		switch as := n.(type) {
		case *ir.ReturnStmt:
			if !changed[fn] {
				return
			}
			values = as.Results
		case *ir.AssignListStmt:
			if as.Op() != ir.OAS2 {
				return
			}
			values, dst = as.Rhs, as.Lhs
		default:
			return
		}
		if len(values) < 2 {
			return
		}
		inner := resultCallInit(values[0])
		if inner == nil || len(inner.Rhs) != 1 {
			return
		}
		call, ok := inner.Rhs[0].(*ir.CallExpr)
		if !ok || !directErrorCall(call) || !changed[errorTarget(call)] {
			return
		}
		sig := call.Fun.Type()
		i := len(values) - 2
		if !inner.Def || sig.NumResults() != len(values) || !verifiedTemps(fn, call.Type().Fields(), inner, values) {
			reject(n, "invalid socket address result tuple")
			return
		}
		if dst != nil && !ir.IsBlank(dst[i]) {
			x, ok := dst[i].(*ir.Name)
			if !ok || x.Defn != n || x.Addrtaken() || x.Curfn != fn || x.Class != ir.PAUTO || x.IsClosureVar() || ir.Reassigned(x) {
				reject(n, "socket address needs a fresh local binding")
				return
			}
			x.SetType(raw)
			locals.Add(x)
		}
		calls[call] = true
		call.SetType(sig.ResultsTuple())
		inner.Lhs[i].SetType(raw)
		if i == 0 {
			values[0].SetType(raw)
		}
	})
	if base.Errors() != 0 {
		return
	}

	slots := socketSlots{bySource: make(map[*ir.Name][]*ir.Name), reads: make(map[*ir.IndexExpr]bool)}
	if len(locals) != 0 {
		slots.materialize(fn, locals)
	}
	// Account for every use of a projected local before general checking.
	// A call's own tuple temporaries were verified as a unit above.
	uses := make(map[*ir.Name]int)
	references := make(map[*ir.Name]int)
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.Name:
			if v.Class == ir.PFUNC && changed[v.Func] {
				references[v]++
			}
			if locals.Has(v) {
				uses[v]++
			}
		case *ir.ClosureExpr:
			for _, captured := range v.Func.ClosureVars {
				if locals.Has(captured.Canonical()) {
					reject(v, "cannot capture a returned socket address")
				}
			}
		case *ir.Decl:
			if locals.Has(v.X) {
				uses[v.X]--
			}
		case *ir.AssignListStmt:
			for _, dst := range v.Lhs {
				if x, ok := dst.(*ir.Name); ok && locals.Has(x) && x.Defn == v {
					uses[x]--
				}
			}
		case *ir.IndexExpr:
			if slots.reads[v] {
				uses[v.X.(*ir.Name)]--
			}
		case *ir.BinaryExpr:
			if x, ok := nilOperand(v).(*ir.Name); ok && locals.Has(x) {
				uses[x]--
				pos := v.Pos()
				v.X = typecheck.Expr(ir.NewIndexExpr(pos, x, ir.NewInt(pos, 0)))
				v.Y = typecheck.Conv(ir.NewInt(pos, 0), v.X.Type())
			}
		case *ir.ReturnStmt:
			if changed[fn] {
				i := fn.Type().NumResults() - 2
				if len(v.Results) != i+2 {
					reject(v, "invalid socket address return")
					return
				}
				if x, ok := v.Results[i].(*ir.Name); ok && locals.Has(x) {
					if len(slots.bySource[x]) != 0 {
						reject(v, "cannot forward a materialized socket address")
					}
					uses[x]--
					return
				}
				if call := trailingErrorCall(v.Results); call == nil || !calls[call] {
					reject(v, "socket address must come from a checked result")
				}
			}
		case *ir.CallExpr:
			if v.Op() == ir.OCALLFUNC && changed[errorTarget(v)] {
				if !calls[v] {
					reject(v, "assign the socket address results to local variables")
				}
				references[errorTarget(v).Nname]--
			}
		}
	})
	for _, count := range references {
		if count != 0 {
			reject(fn, "socket address result requires a direct call")
			break
		}
	}
	for x, count := range uses {
		if count != 0 {
			reject(x, "unsupported use of returned socket address")
		}
	}
}
