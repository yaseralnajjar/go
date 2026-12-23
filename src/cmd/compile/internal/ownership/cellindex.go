// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Taking an address evaluates its subscripts once, even if no one
// subsequently reads through the pointer. Prove bounds at that site.
// A later guard at a dereference cannot justify deleting a fault here.
type cellIndices map[ir.Node]indexInterval

// Keep the exact progression for immutable indices, including range
// keys and strides. For mutable indices, combine the possible selections
// at the borrow. A bounds-only proof still permits the entire array.
func proveCellIndices(fn *ir.Func, workers workerRoots, selection cellSelection) cellIndices {
	proved := make(cellIndices)
	var facts indexIntervals
	oracle := indexOracle(fn)
	events := make(map[ir.Node]*flowPoint)
	ir.VisitList(fn.Body, func(n ir.Node) {
		if r, ok := n.(*ir.RangeStmt); ok && r.Def && r.Key != nil {
			facts.recordRange(fn, r, oracle())
			return
		}
		facts.recordDefinition(fn, n, oracle)
		index, size := selection(n)
		if size <= 0 || !stableOffset(index) || ir.Any(index, func(n ir.Node) bool {
			x, ok := n.(*ir.Name)
			if !ok {
				return false
			}
			if x.Curfn != fn || x.Addrtaken() || x.AutoTemp() || !x.Type().IsInteger() {
				return true
			}
			// Worker lifting must prove the source is immutable and
			// replace this capture with a value parameter. The second
			// pass admits no closure variables, even in a worker.
			if x.IsClosureVar() {
				return !workers.captures(fn, x)
			}
			return x.Class != ir.PAUTO && x.Class != ir.PPARAM
		}) {
			return
		}
		if r := facts.interval(index); r.hi < uint64(size) {
			proved[n] = r
		} else {
			events[n] = nil
		}
	})
	if len(events) == 0 {
		return proved
	}
	r := new(valueFlow).graph(fn, events)
	if r == nil {
		return proved
	}
	ranges := r.selectionRanges(events, selection)
	proofs := make(map[ir.Node]*valueProof)
	for site, point := range events {
		if point == nil {
			continue
		}
		index, size := selection(site)
		if b, ok := ranges[site]; ok && b.hi < uint64(size) {
			proved[site] = b
		} else if indexOperand(index, size) != nil {
			proofs[site] = r.require(r.indexNeed(index, size, point))
		}
	}
	r.solve()
	for site, proof := range proofs {
		if proof != nil && !proof.failed {
			_, size := selection(site)
			proved[site] = interval(0, uint64(size-1))
		}
	}
	return proved
}

// Check the saved expression in its own frame. Later workers may only
// see the lifted parameter, and walk may already have changed the
// origin's control flow by the time those workers are compiled.
func verifyCellIndices(pkg *ir.Package, fn *ir.Func) bool {
	keys := pkg.OwnershipCellOrigins[fn]
	if len(keys) == 0 {
		return true
	}
	// Reconstruct the selection from its defining store. Neither the
	// bounded bit nor the saved interval proves anything about the new IR.
	proved := proveCellIndices(fn, nil, func(n ir.Node) (ir.Node, int64) {
		if as, ok := n.(*ir.AssignStmt); ok && as.Def && as.Y != nil {
			if x, ok := as.X.(*ir.Name); ok && x.Defn == as && pkg.OwnershipCellIndices[x].Origin == x {
				return as.Y, pkg.OwnershipCellIndices[x].Length
			}
		}
		return nil, 0
	})
	writes := indexOracle(fn)()
	for _, key := range keys {
		saved := pkg.OwnershipCellIndices[key]
		r, ok := proved[key.Defn]
		if !ok || key.Curfn != fn || saved.Origin != key || writes.Reassigned(key) ||
			r != (indexInterval{saved.Lo, saved.Hi, saved.Step}) {
			return false
		}
	}
	return true
}

func saveCellIndex(fn *ir.Func, expr ir.Node, r indexInterval, length int64, saves *ir.Nodes) *ir.Name {
	pos := expr.Pos()
	pkg := typecheck.Target
	key := fn.NewLocal(pos, typecheck.LookupNum(".ownershipSelector", len(fn.Dcl)), expr.Type())
	def := ir.NewAssignStmt(pos, key, expr)
	key.Defn, def.Def = def, true
	def.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, key))
	saves.Append(typecheck.Stmt(def))
	if pkg.OwnershipCellIndices == nil {
		pkg.OwnershipCellIndices = make(map[*ir.Name]ir.OwnershipCellIndex)
		pkg.OwnershipCellOrigins = make(map[*ir.Func][]*ir.Name)
	}
	pkg.OwnershipCellIndices[key] = ir.OwnershipCellIndex{
		Origin: key, Length: length, Lo: r.lo, Hi: r.hi, Step: r.step,
	}
	pkg.OwnershipCellOrigins[fn] = append(pkg.OwnershipCellOrigins[fn], key)
	return key
}

// Commit only after checking the entire alias set. Each original
// declaration becomes a list of immutable scalar assignments in path
// order. Copies and reborrows share the same saved selectors.
func (b cellBinding) saveIndices(fn *ir.Func, as *ir.AssignStmt) ir.Nodes {
	var saves ir.Nodes
	for _, e := range b.endpoints {
		e.key = saveCellIndex(fn, e.expr, e.span, int64(e.span.hi)+1, &saves)
	}
	addr, ok := as.Y.(*ir.AddrExpr)
	if !ok || addr.X.Op() == ir.ODEREF {
		return saves
	}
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
			r, ok := b.indices[v]
			if !ok {
				reject(v, "cannot reconstruct shared array index")
				return
			}
			// The original selector is pure and cannot trap. A singleton
			// needs neither a local snapshot nor a worker parameter.
			if r.lo == r.hi {
				v.Index = ir.NewBasicLit(pos, v.Index.Type(), constant.MakeUint64(r.lo))
				return
			}
			// Recheck in the original coordinates, even if the
			// captured array exposes a larger backing store.
			var length int64
			if v.X.Type().IsSlice() {
				length = b.bounds().length.min
			} else {
				length = v.X.Type().NumElem()
			}
			v.Index = saveCellIndex(fn, v.Index, r, length, &saves)
			v.SetBounded(true)
		}
	}
	save(b.path)
	return saves
}

// Thread a local through the same registered closure chain as the
// original capture. Pointer bindings still have to pass the shared
// owner checks before the compiler can lift a worker.
func captureLocal(fn *ir.Func, key *ir.Name) *ir.Name {
	if fn == key.Curfn {
		return key
	}
	for _, v := range fn.ClosureVars {
		if v.Canonical() == key {
			return v
		}
	}
	return ir.NewClosureVar(key.Pos(), fn, captureLocal(fn.ClosureParent, key))
}
