// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A buffer record borrows a single array. The receiver and its backing
// array are one exclusive loan. The record never owns a second drop.
func bufferRecord(t *types.Type) bool {
	if !recordReceiver(t) || t.Sym() != nil || t.Elem().Size() > ir.MaxImplicitStackVarSize {
		return false
	}
	found := false
	for _, f := range t.Elem().Fields() {
		if scalar(f.Type) {
			continue
		}
		if found || !view(f.Type) || !scalar(f.Type.Elem()) {
			return false
		}
		found = true
	}
	return found
}

func borrowedRecord(t *types.Type) bool { return textRecord(t) || bufferRecord(t) }

func bufferProjection(n ir.Node) *ir.Name {
	v, ok := n.(*ir.SelectorExpr)
	if !ok || v.Op() != ir.ODOTPTR || len(v.Init()) != 0 || !view(v.Type()) || v.Selection == nil {
		return nil
	}
	x, ok := v.X.(*ir.Name)
	if !ok || !bufferRecord(x.Type()) {
		return nil
	}
	return x
}

func nilBuffer(n ir.Node) bool {
	return n.Op() == ir.ONIL && len(n.Init()) == 0 && view(n.Type())
}

// A call borrows the original header. Parameters and stack arrays stay
// live for the duration of the borrow. For an owned allocation the frame
// verifier must also find the binding and its exact release.
func bufferSource(fn *ir.Func, n ir.Node) *ir.Name {
	x, ok := n.(*ir.Name)
	if !ok || x.Curfn != fn || x.AutoTemp() || !view(x.Type()) || !scalar(x.Type().Elem()) ||
		!borrowedSliceParam(x) && stackSliceDef(x) == nil && !ownedBufferSource(x) {
		return nil
	}
	return x
}

func ownedBufferSource(x *ir.Name) bool {
	if x.Class != ir.PAUTO || x.Addrtaken() || x.IsClosureVar() || ir.Reassigned(x) {
		return false
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != x {
		return false
	}
	m, ok := as.Y.(*ir.MakeExpr)
	return ok && m.Op() == ir.OMAKESLICE && ownedMake(m)
}

// Match the exact source slot again after the allocator has been
// lowered. Only a named slice can initialize the one buffer field.
func bufferBinding(as *ir.AssignStmt) (*ir.Name, *ir.StructKeyExpr, *ir.Name) {
	x, ok := as.X.(*ir.Name)
	if !ok || x.Defn != as || x.Addrtaken() || x.AutoTemp() || !bufferRecord(x.Type()) {
		return nil, nil, nil
	}
	lit := borrowedLiteral(x)
	if lit != nil {
		for _, elt := range lit.List {
			if k, ok := elt.(*ir.StructKeyExpr); ok && view(k.Field.Type) {
				if src, ok := k.Value.(*ir.Name); ok && src.Curfn == x.Curfn && src.Type() == k.Field.Type {
					return x, k, src
				}
			}
		}
	}
	return nil, nil, nil
}

type bufferLoans struct {
	owned  map[*ir.Name]*ir.Name          // owner and each of its receivers to the same allocation
	plans  map[*ir.Name]*joinedLoan       // receiver to loan of its array
	inputs map[*ir.StructKeyExpr]*ir.Name // exact initializer to backing array
	fields map[*ir.AssignStmt]*ir.Name    // projected header to receiver
}

func (b *bufferLoans) bind(x *ir.Name, frame frameDefs) bool {
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok {
		return false
	}
	v, k, src := bufferBinding(as)
	if v != x || bufferSource(x.Curfn, src) == nil || ir.Reassigned(x) {
		return false
	}
	if b.plans == nil {
		b.plans = make(map[*ir.Name]*joinedLoan)
		b.inputs = make(map[*ir.StructKeyExpr]*ir.Name)
	}
	b.plans[x] = &joinedLoan{decl: as, sources: map[*ir.AssignStmt]loan{as: whole(src)}, roots: map[*ir.Name]bool{src: true}}
	b.inputs[k] = src
	if frame[src] != nil {
		if b.owned == nil {
			b.owned = make(map[*ir.Name]*ir.Name)
		}
		b.owned[x], b.owned[src] = src, src
	}
	return true
}

// Each receiver may expose its buffer through one private header. Keep
// the cursor accessible through scalar projections, but prohibit another
// call through the receiver while its array is exposed.
func (b *bufferLoans) project(fn *ir.Func, x *ir.Name, n, parent ir.Node) bool {
	as, ok := parent.(*ir.AssignStmt)
	if !ok || !as.Def || as.Y != n || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() {
		return false
	}
	v, ok := as.X.(*ir.Name)
	if !ok || v.Class != ir.PAUTO || v.Defn != as || v.Curfn != fn || v.Addrtaken() || v.IsClosureVar() || ir.Reassigned(v) {
		return false
	}
	if b.fields == nil {
		b.fields = make(map[*ir.AssignStmt]*ir.Name)
	}
	b.fields[as] = x
	return true
}

// Account for every use of the original slice. A header alias, retained
// element address or asynchronous use could survive into the loan. Only
// leaf operations and synchronous calls without reference results may
// access the source on either side of the loan.
func (b *bufferLoans) sourceUses(fn *ir.Func, lowered bool) bool {
	roots := make(map[*ir.Name]bool)
	for _, src := range b.inputs {
		roots[src] = true
	}
	var invalid func(ir.Node, ir.Node, ir.Node) bool
	invalid = func(n, parent, grand ir.Node) bool {
		switch x := n.(type) {
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				if roots[v.Canonical()] {
					return true
				}
			}
		case *ir.Name:
			if !roots[x] {
				return false
			}
			switch p := parent.(type) {
			case *ir.Decl:
				return p.X != x
			case *ir.AssignStmt:
				return p != x.Defn || p.X != x
			case *ir.StructKeyExpr:
				return b.inputs[p] != x
			case *ir.UnaryExpr:
				if lowered && p.Op() == ir.OSPTR {
					// A sized allocation records its base for cleanup. The
					// frame audit checks the complete store, including its
					// destination, capacity guard and element width.
					as, ok := x.Defn.(*ir.AssignStmt)
					if !ok || as.X != x || p.X != x || len(p.Init()) != 0 {
						return true
					}
					call, ok := as.Y.(*ir.CallExpr)
					return !ok || typecheck.Target.OwnershipSliceMakes[call] == nil || typecheck.Target.OwnershipAppends[call] == nil
				}
				return p.Op() != ir.OLEN && p.Op() != ir.OCAP && p.Op() != ir.OCLEAR
			case *ir.RangeStmt:
				// Range copies scalar elements. The loan graph records
				// the initial header and every subsequent element read.
				return p.X != x
			case *ir.IndexExpr:
				return p.X != x || p.Op() != ir.OINDEX || grand == nil || grand.Op() == ir.OADDR
			case *ir.BinaryExpr:
				return p.Op() != ir.OCOPY
			case *ir.CallExpr:
				f := directTarget(p)
				return f == nil || p.GoDefer || p.DeferAt != nil || len(p.KeepAlive) != 0 ||
					grand != nil && (grand.Op() == ir.OGO || grand.Op() == ir.ODEFER) ||
					!plainResults(f.Type())
			}
			return true
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return invalid(child, n, parent) })
	}
	return !invalid(fn, nil, nil)
}

// Inference uses the forward transfer rules for a loan with a single
// possible source. After lowering, independently walk back from every
// use to the original literal, checking for an intervening owner access.
func (b *bufferLoans) check(fn *ir.Func, lowered bool) bool {
	if len(b.plans) == 0 {
		return true
	}
	if !b.sourceUses(fn, lowered) {
		return false
	}
	g, entry := joinedGraph(fn, b.plans, nil)
	if !g.valid {
		return false
	}
	for x, plan := range b.plans {
		if !lowered {
			if !plan.safe(g.forward, entry, x, nil) {
				return false
			}
			continue
		}
		v, k, src := bufferBinding(plan.decl)
		origin := plan.sources[plan.decl]
		if v != x || src != origin.root || b.inputs[k] != src || !plan.verify(g, entry, x, origin, nil) {
			return false
		}
	}
	return true
}
