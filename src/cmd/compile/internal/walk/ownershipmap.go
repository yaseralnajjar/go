// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package walk

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// localBoolMaps associates a checked source map with two private slots.
// The value in an absent slot is always zero. No map header is materialized.
type localBoolMaps map[*ir.Name]*ir.Name

func lowerBoolMaps(fn *ir.Func, names []*ir.Name) {
	maps := make(localBoolMaps, len(names))
	for _, p := range names {
		if p.Class != ir.PAUTO || p.Addrtaken() || p.Esc() == ir.EscHeap {
			base.ErrorfAt(p.Pos(), 0, "ownership: map storage must stay local")
			return
		}
		slot := types.NewStruct([]*types.Field{
			types.NewField(p.Pos(), typecheck.Lookup(".value"), p.Type().Elem()),
			types.NewField(p.Pos(), typecheck.Lookup(".present"), types.Types[types.TBOOL]),
		})
		maps[p] = typecheck.TempAt(p.Pos(), fn, types.NewArray(slot, 2))
	}
	maps.editList(fn.Body)
	// No map header exists. New order or optimization patterns must not
	// reach native map lowering, even for operations legal on a nil map.
	ir.VisitList(fn.Body, func(n ir.Node) {
		if n.Type() != nil && n.Type().IsMap() {
			base.ErrorfAt(n.Pos(), 0, "ownership: unsupported use of local map after ordering")
		}
	})
}

// order has sequenced all map operands, including calls in keys and values.
// Preserve conditional initializers at the node on which order placed them.
func (m localBoolMaps) editList(list ir.Nodes) {
	for i, n := range list {
		list[i] = m.edit(n)
	}
}

func (m localBoolMaps) edit(n ir.Node) ir.Node {
	init := ir.TakeInit(n)
	m.editList(init)
	return ir.InitExpr(init, m.replace(n))
}

func (m localBoolMaps) storage(n ir.Node) *ir.Name {
	p, _ := n.(*ir.Name)
	return m[p]
}

func boolMapSlot(pos src.XPos, storage *ir.Name, index ir.Node) ir.Node {
	slot := ir.NewIndexExpr(pos, storage, index)
	slot.SetBounded(true) // index is a converted bool or one of the constants 0 and 1
	return typecheck.Expr(slot)
}

func (m localBoolMaps) replace(n ir.Node) ir.Node {
	pos := n.Pos()
	switch n := n.(type) {
	case *ir.Decl:
		if storage := m[n.X]; storage != nil {
			n.X = storage
			return n
		}
	case *ir.AssignStmt:
		if storage := m.storage(n.X); storage != nil {
			if mk, ok := n.Y.(*ir.MakeExpr); ok && mk.Op() == ir.OMAKEMAP &&
				mk.Esc() == ir.EscNone && len(mk.Init()) == 0 && mk.Len != nil && len(mk.Len.Init()) == 0 && ir.IsZero(mk.Len) {
				return typecheck.Stmt(ir.NewAssignStmt(pos, storage, nil))
			}
		}
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEXMAP && m.storage(idx.X) != nil {
			return m.store(n, idx, n.Y)
		}
	case *ir.AssignOpStmt:
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEXMAP && m.storage(idx.X) != nil {
			return m.store(n, idx, n.Y)
		}
	case *ir.AssignListStmt:
		if n.Op() == ir.OAS2MAPR {
			idx := n.Rhs[0].(*ir.IndexExpr)
			if storage := m.storage(idx.X); storage != nil {
				slot := boolMapSlot(pos, storage, m.key(idx))
				tmp := typecheck.TempAt(pos, ir.CurFunc, slot.Type())
				save := typecheck.Stmt(ir.NewAssignStmt(pos, tmp, slot))
				n.SetOp(ir.OAS2)
				n.Rhs = ir.Nodes{typecheck.DotField(pos, tmp, 0), typecheck.DotField(pos, tmp, 1)}
				return ir.NewBlockStmt(pos, ir.Nodes{save, n})
			}
		}
	case *ir.IndexExpr:
		if n.Op() == ir.OINDEXMAP && !n.Assigned {
			if storage := m.storage(n.X); storage != nil {
				slot := boolMapSlot(pos, storage, byteindex(m.edit(n.Index)))
				return typecheck.DotField(pos, slot, 0)
			}
		}
	case *ir.CallExpr:
		if n.Op() == ir.ODELETE {
			if storage := m.storage(n.Args[0]); storage != nil {
				slot := boolMapSlot(pos, storage, byteindex(m.edit(n.Args[1])))
				return typecheck.Stmt(ir.NewAssignStmt(pos, slot, nil))
			}
		}
	case *ir.UnaryExpr:
		if storage := m.storage(n.X); storage != nil {
			switch n.Op() {
			case ir.OCLEAR:
				return typecheck.Stmt(ir.NewAssignStmt(pos, storage, nil))
			case ir.OLEN:
				present := func(i int64) ir.Node {
					slot := boolMapSlot(pos, storage, ir.NewInt(pos, i))
					return byteindex(typecheck.DotField(pos, slot, 1))
				}
				return typecheck.Expr(ir.NewBinaryExpr(pos, ir.OADD, present(0), present(1)))
			}
		}
	}
	ir.EditChildren(n, m.edit)
	return n
}

// A map index used as an assignment operand does not pass through edit
// directly. Retain any initializer that order attached to that operand.
func (m localBoolMaps) key(idx *ir.IndexExpr) ir.Node {
	init := ir.TakeInit(idx)
	m.editList(init)
	return ir.InitExpr(init, byteindex(m.edit(idx.Index)))
}

func (m localBoolMaps) store(as ir.Node, idx *ir.IndexExpr, rhs ir.Node) ir.Node {
	pos := as.Pos()
	storage := m.storage(idx.X)
	key := typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TINT])
	save := typecheck.Stmt(ir.NewAssignStmt(pos, key, m.key(idx)))
	field := func(i int) ir.Node { return typecheck.DotField(pos, boolMapSlot(pos, storage, key), i) }
	switch n := as.(type) {
	case *ir.AssignStmt:
		n.X, n.Y = field(0), m.edit(rhs)
	case *ir.AssignOpStmt:
		n.X, n.Y = field(0), m.edit(rhs)
	}
	insert := typecheck.Stmt(ir.NewAssignStmt(pos, field(1), ir.NewBool(pos, true)))
	return ir.NewBlockStmt(pos, ir.Nodes{save, as, insert})
}
