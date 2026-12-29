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
func socketResult(sig *types.Type) bool { return socketResultIndex(sig) >= 0 }

// Identify the address by its type. Status words and operation names
// can occur on either side of it. Only one slot may carry identity.
func socketResultIndex(sig *types.Type) int {
	if sig.HasShape() || sig.IsVariadic() {
		return -1
	}
	index := -1
	for i, f := range errorPrefix(sig.Results(), false) {
		t := f.Type
		if copyResult(t) {
			continue
		}
		if index >= 0 || !t.IsInterface() || t.Sym() == nil || t.Sym().Pkg == nil || t.Sym().Pkg.Path != "syscall" || t.Sym().Name != "Sockaddr" {
			return -1
		}
		index = i
	}
	return index
}

func rawSocketAddress() *types.Type {
	return types.NewArray(types.Types[types.TUINT8], 112)
}

// Lower complete tuples before inferring the ordinary error convention.
// The interface can cross package boundaries through direct forwarding
// functions and methods. No function value or unchecked producer
// gets this ABI.
func lowerSocketResults(pkg *ir.Package) {
	changed := make(map[*ir.Func]int)
	for _, fn := range pkg.Funcs {
		if i := socketResultIndex(fn.Type()); i >= 0 && fn.Sym().Pkg == types.LocalPkg && fn.Sym().Linkname == "" && !fn.IsClosure() && !fn.Wrapper() {
			changed[fn] = i
		}
	}
	for fn, fact := range pkg.OwnershipSummaries {
		if i := socketResultIndex(fn.Type()); fact.ErrorResult && i >= 0 {
			changed[fn] = i
		}
	}
	if len(changed) == 0 {
		return
	}
	raw := rawSocketAddress()
	for fn, i := range changed {
		if fn.Sym().Pkg == types.LocalPkg && fn.Type().Result(i).Sym != nil {
			reject(fn, "named socket address results are unsupported")
			return
		}
		replaceResultRange(fn, i, i+1, raw)
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { lowerSocketBindings(fn, changed, raw) })
		if base.Errors() != 0 {
			return
		}
	}
}

func lowerSocketBindings(fn *ir.Func, changed map[*ir.Func]int, raw *types.Type) {
	locals := make(ir.NameSet)
	calls := make(map[*ir.CallExpr]bool)
	ir.VisitList(fn.Body, func(n ir.Node) {
		var values, dst ir.Nodes
		switch as := n.(type) {
		case *ir.ReturnStmt:
			if _, ok := changed[fn]; !ok {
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
		if !ok || !directErrorCall(call) {
			return
		}
		target := errorTarget(call)
		i, ok := changed[target]
		if !ok {
			return
		}
		sig := target.Type()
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
		refreshErrorCall(call, target)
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
			if _, ok := changed[v.Func]; v.Class == ir.PFUNC && ok {
				references[v]++
			}
			if locals.Has(v) {
				uses[v]++
			}
		case *ir.SelectorExpr:
			if v.Selection != nil && (v.Op() == ir.OMETHEXPR || v.Op() == ir.OMETHVALUE || v.Op() == ir.ODOTMETH) {
				if x := ir.MethodExprName(v); x != nil {
					if _, ok := changed[x.Func]; ok {
						references[x]++
					}
				}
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
			if i, ok := changed[fn]; ok {
				if len(v.Results) != fn.Type().NumResults() {
					reject(v, "invalid socket address return")
					return
				}
				if val := v.Results[i]; ir.IsNil(val) && len(val.Init()) == 0 {
					v.Results[i] = typecheck.Expr(ir.NewZero(val.Pos(), raw))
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
			target := errorTarget(v)
			if _, ok := changed[target]; ok {
				if !calls[v] {
					reject(v, "assign the socket address results to local variables")
				}
				references[target.Nname]--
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
