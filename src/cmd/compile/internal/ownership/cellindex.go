// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Taking an address evaluates its subscripts once, even if no one
// subsequently reads through the pointer. Prove bounds at that site.
// A later guard at a dereference cannot justify deleting a fault here.
type cellIndices map[*ir.IndexExpr]*valueProof

func (indices *cellIndices) check(fn *ir.Func, at *ir.IndexExpr) bool {
	if !stableOffset(at.Index) || ir.Any(at.Index, func(n ir.Node) bool {
		x, ok := n.(*ir.Name)
		return ok && (x.Curfn != fn || x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() || x.AutoTemp() || !x.Type().IsInteger())
	}) {
		return false
	}
	size := at.X.Type().NumElem()
	if indexFits(at.Index, size) {
		return true
	}
	if indexOperand(at.Index, size) == nil {
		return false
	}
	if *indices == nil {
		*indices = proveCellIndices(fn)
	}
	proof := (*indices)[at]
	return proof != nil && !proof.failed
}

// Ask the same reaching-value solver as ordinary array accesses. Keep
// the answers separate from the bounded bits used by later passes.
func proveCellIndices(fn *ir.Func) cellIndices {
	f := valueFlow{points: make(map[*ir.IndexExpr]*flowPoint)}
	for _, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def {
			continue
		}
		addr, ok := as.Y.(*ir.AddrExpr)
		if !ok {
			continue
		}
		ir.Visit(addr.X, func(n ir.Node) {
			if at, ok := n.(*ir.IndexExpr); ok && at.Op() == ir.OINDEX && at.X.Type().IsArray() && indexOperand(at.Index, at.X.Type().NumElem()) != nil {
				f.points[at] = nil
			}
		})
	}
	proofs := make(cellIndices)
	if r := f.graph(fn, nil); r != nil {
		for at, p := range f.points {
			if p != nil {
				proofs[at] = r.require(r.indexNeed(at, p))
			}
		}
		r.solve()
	}
	return proofs
}

// Commit only after checking the entire alias set. Each original
// declaration becomes a list of immutable scalar assignments in path
// order. Copies and reborrows share the same saved selectors.
func (bindings cellBindings) saveIndices(pkg *ir.Package, fn *ir.Func) {
	for i, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Defn != as || !bindings.replaced(x) {
			continue
		}
		addr, ok := as.Y.(*ir.AddrExpr)
		if !ok || addr.X.Op() == ir.ODEREF {
			continue
		}
		var saves ir.Nodes
		var save func(ir.Node)
		save = func(n ir.Node) {
			switch v := n.(type) {
			case *ir.SelectorExpr:
				save(v.X)
			case *ir.IndexExpr:
				save(v.X)
				if v.Index.Op() == ir.OLITERAL {
					return
				}
				pos := v.Index.Pos()
				key := fn.NewLocal(pos, typecheck.LookupNum(".ownershipSelector", len(fn.Dcl)), v.Index.Type())
				def := ir.NewAssignStmt(pos, key, v.Index)
				key.Defn, def.Def = def, true
				def.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, key))
				saves.Append(typecheck.Stmt(def))
				if pkg.OwnershipCellLimits == nil {
					pkg.OwnershipCellLimits = make(map[*ir.Name]int64)
				}
				pkg.OwnershipCellLimits[key] = v.X.Type().NumElem()
				v.Index = key
				v.SetBounded(true)
			}
		}
		save(bindings[x].path)
		if len(saves) > 0 {
			fn.Body[i] = ir.NewBlockStmt(as.Pos(), saves)
		}
	}
}

// Forward a selector through the same registered closure chain as
// the original pointer. Only the scalar crosses a stack boundary.
func captureIndex(fn *ir.Func, key *ir.Name) *ir.Name {
	if fn == key.Curfn {
		return key
	}
	for _, v := range fn.ClosureVars {
		if v.Canonical() == key {
			return v
		}
	}
	return ir.NewClosureVar(key.Pos(), fn, captureIndex(fn.ClosureParent, key))
}
