// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func (p *indexedStore) constantSlot(n ir.Node) (int64, bool) {
	idx, ok := n.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || len(idx.Init()) != 0 || len(idx.Index.Init()) != 0 {
		return 0, false
	}
	v, ok := idx.X.(*ir.Name)
	if !ok || v.Outer != p.vector {
		return 0, false
	}
	i := bound(idx.Index, -1)
	return i, i >= 0 && i < p.size
}

// The handler is the vector's only observer. The source-use count in
// projections excludes all writes and aliases. Each successful store
// publishes a non-nil pointer to a fresh scalar. Copy just that scalar
// so the handler can see the latest committed write even on a partial exit.
func (p *indexedStore) collectLoads(handler *ir.Func) {
	elem := p.vector.Type().Elem().Elem()
	if !scalar(elem) || !smallAggregate(types.NewArray(elem, p.size)) {
		return
	}
	for i, dst := range p.lhs {
		if _, ok := dst.(*ir.IndexExpr); !ok {
			continue
		}
		call, ok := p.rhs[i].(*ir.CallExpr)
		if !ok || !pointerFactory(call, true) {
			return
		}
	}
	for _, stmt := range handler.Body {
		p.guardedLoads(stmt, nil, 0)
	}
}

// The two results are the slots known present on the true and false
// edges. At a join, retain only facts established on both paths. Unknown
// expressions carry existing facts through without granting new ones.
func (p *indexedStore) guardedLoads(n, parent ir.Node, present uint64) (yes, no uint64) {
	if i, ok := p.nilTests[n]; ok {
		if n.Op() == ir.ONE {
			return present | 1<<i, present
		}
		return present, present | 1<<i
	}
	switch x := n.(type) {
	case *ir.IfStmt:
		then, other := p.guardedLoads(x.Cond, x, present)
		for _, stmt := range x.Body {
			p.guardedLoads(stmt, x, then)
		}
		for _, stmt := range x.Else {
			p.guardedLoads(stmt, x, other)
		}
		return present, present
	case *ir.LogicalExpr:
		t, f := p.guardedLoads(x.X, x, present)
		if x.Op() == ir.OANDAND {
			t2, f2 := p.guardedLoads(x.Y, x, t)
			return t2, f & f2
		}
		t2, f2 := p.guardedLoads(x.Y, x, f)
		return t & t2, f2
	case *ir.UnaryExpr:
		if x.Op() == ir.ONOT {
			t, f := p.guardedLoads(x.X, x, present)
			return f, t
		}
	case *ir.StarExpr:
		if i, ok := p.constantSlot(x.X); ok && len(x.Init()) == 0 && present&(1<<i) != 0 && scalarRead(x, parent) {
			if p.loads == nil {
				p.loads = make(map[ir.Node]int64)
			}
			p.loads[x] = i
			return present, present
		}
	case *ir.ClosureExpr, *ir.GoDeferStmt:
		return present, present
	}
	ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
		p.guardedLoads(child, n, present)
		return false
	})
	return present, present
}

func (p *indexedStore) installPayload(fn, handler *ir.Func, edits map[ir.Node]ir.Node) (*ir.Name, ir.Node) {
	if len(p.loads) == 0 {
		return nil, nil
	}
	pos := p.def.Pos()
	t := types.NewArray(p.vector.Type().Elem().Elem(), p.size)
	as := ir.NewAssignStmt(pos, ir.BlankNode, nil)
	data := bindOwnerSlot(fn, as, t)
	init := typecheck.Stmt(as)
	capture := ir.NewClosureVar(pos, handler, data)
	for load, i := range p.loads {
		edits[load] = typecheck.Expr(ir.NewIndexExpr(load.Pos(), capture, ir.NewInt(load.Pos(), i)))
	}
	return data, init
}
