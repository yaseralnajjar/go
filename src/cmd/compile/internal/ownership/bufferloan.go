// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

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

// Expand constructors before the calling convention is known. The
// input must be a stable local name. bind checks its storage class
// once the frame has been built, including imported tuple results.
func bufferSource(fn *ir.Func, n ir.Node) *ir.Name {
	x, ok := n.(*ir.Name)
	if !ok || x.Curfn != fn || x.AutoTemp() || !view(x.Type()) || !scalar(x.Type().Elem()) ||
		x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() || ir.Reassigned(x) {
		return nil
	}
	return x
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
	if frame[src] == nil && !borrowedSliceParam(src) && stackSliceDef(src) == nil {
		return false
	}
	if b.inputs == nil {
		b.inputs = make(map[*ir.StructKeyExpr]*ir.Name)
	}
	b.borrow(as, whole(src))
	b.inputs[k] = src
	if frame[src] != nil {
		if b.owned == nil {
			b.owned = make(map[*ir.Name]*ir.Name)
		}
		b.owned[x], b.owned[src] = src, src
	}
	return true
}

// Each projection must introduce a fresh header. The receiver may
// expose the same array again once this projection is dead.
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

func (b *bufferLoans) borrow(as *ir.AssignStmt, source loan) {
	if b.plans == nil {
		b.plans = make(map[*ir.Name]*joinedLoan)
	}
	b.plans[as.X.(*ir.Name)] = &joinedLoan{
		decl:    as,
		sources: map[*ir.AssignStmt]loan{as: source},
		roots:   map[*ir.Name]bool{source.root: true},
	}
}

// A sole projection of an unforwarded receiver has the whole call to
// itself. Otherwise the same flow proof that protects the original
// array must protect each subsequent loan of the receiver field.
func (b *bufferLoans) reborrows(forwarded ir.NameSet) {
	if len(b.fields) == 0 {
		return
	}
	var seen ir.NameSet
	for _, receiver := range b.fields {
		if seen.Has(receiver) {
			forwarded.Add(receiver)
		}
		seen.Add(receiver)
	}
	for as, receiver := range b.fields {
		if forwarded.Has(receiver) {
			b.borrow(as, whole(receiver).field(as.Y.(*ir.SelectorExpr)))
		}
	}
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
	for x := range b.plans {
		if view(x.Type()) {
			roots[x] = true
		}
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
			case *ir.AssignListStmt:
				return p != x.Defn || b.owned[x] != x || frameResult(p, x).Call == nil
			case *ir.StructKeyExpr:
				return b.inputs[p] != x
			case *ir.UnaryExpr:
				if lowered && p.Op() == ir.OSPTR {
					// An acquired array records its base for cleanup. The
					// frame audit checks the complete store, including its
					// destination, capacity guard and element width.
					call := frameResult(x.Defn, x).Call
					return call == nil || b.owned[x] != x || p.X != x || len(p.Init()) != 0 ||
						!call.Type().IsFuncArgStruct() && typecheck.Target.OwnershipAppends[call] == nil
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
		as := plan.decl
		origin := plan.sources[as]
		if view(x.Type()) {
			receiver := bufferProjection(as.Y)
			if receiver == nil || receiver != b.fields[as] || as.X != x || x.Defn != as || !as.Def ||
				origin != whole(receiver).field(as.Y.(*ir.SelectorExpr)) {
				return false
			}
		} else if v, k, src := bufferBinding(as); v != x || src != origin.root || b.inputs[k] != src {
			return false
		}
		if !plan.verify(g, entry, x, origin, nil) {
			return false
		}
	}
	return true
}
