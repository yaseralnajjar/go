// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package walk

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/ownership"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Check every function, including wrappers created after the ownership pass.
// Runtime type operands are hidden IR children. A dictionary slot omitted
// from this mode must never turn into a native load of a nil descriptor.
func survivingMapRType(fn *ir.Func) ir.Node {
	var found ir.Node
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if conv, ok := n.(*ir.ConvExpr); ok && conv.OwnershipMapRType() {
			found = n
			return true
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, stmt := range fn.Body {
		if visit(stmt) {
			break
		}
	}
	return found
}

// localMaps associates each checked source map with its private storage.
type localMaps map[*ir.Name]*ir.Name

func lowerLocalMaps(fn *ir.Func, names []*ir.Name) {
	maps := make(localMaps, len(names))
	for _, p := range names {
		if p.Class != ir.PAUTO || p.Addrtaken() || p.Esc() == ir.EscHeap {
			base.ErrorfAt(p.Pos(), 0, "ownership: map storage must stay local")
			return
		}
		if !p.Type().Key().IsBoolean() || p.Type().Elem().IsPtr() {
			// Layout shared with runtime.ownershipIntMap and runtime.ownershipStringMap.
			fields := []*types.Field{
				types.NewField(p.Pos(), typecheck.Lookup(".base"), types.NewPtr(types.Types[types.TUINT8])),
				types.NewField(p.Pos(), typecheck.Lookup(".used"), types.Types[types.TUINTPTR]),
				types.NewField(p.Pos(), typecheck.Lookup(".capacity"), types.Types[types.TUINTPTR]),
			}
			// Pointer maps append a private store whose slot numbers
			// are the only payloads visible to the scalar index.
			if p.Type().Elem().IsPtr() {
				fields = append(fields,
					types.NewField(p.Pos(), typecheck.Lookup(".slots"), types.NewPtr(types.Types[types.TUINT8])),
					types.NewField(p.Pos(), typecheck.Lookup(".limit"), types.Types[types.TUINTPTR]),
					types.NewField(p.Pos(), typecheck.Lookup(".free"), types.Types[types.TUINTPTR]))
			}
			record := typecheck.TempAt(p.Pos(), fn, types.NewStruct(fields))
			record.SetAddrtaken(true)
			record.SetNonMergeable(true)
			maps[p] = record
			continue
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
func (m localMaps) editList(list ir.Nodes) {
	for i, n := range list {
		list[i] = m.edit(n)
	}
}

func (m localMaps) edit(n ir.Node) ir.Node {
	init := ir.TakeInit(n)
	m.editList(init)
	return ir.InitExpr(init, m.replace(n))
}

func (m localMaps) storage(n ir.Node) *ir.Name {
	p, _ := n.(*ir.Name)
	return m[p]
}

func boolMapSlot(pos src.XPos, storage *ir.Name, index ir.Node) ir.Node {
	slot := ir.NewIndexExpr(pos, storage, index)
	slot.SetBounded(true) // index is a converted bool or one of the constants 0 and 1
	return typecheck.Expr(slot)
}

func (m localMaps) replace(n ir.Node) ir.Node {
	pos := n.Pos()
	switch n := n.(type) {
	case *ir.RangeStmt:
		if storage := m.storage(n.X); storage != nil {
			return m.rangeMap(n, storage)
		}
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
				if idx.Type().IsPtr() {
					tmp := typecheck.TempAt(pos, ir.CurFunc, idx.Type())
					load := pointerRecordCall(pos, "Load", storage, idx.X.Type(), mapKey(m.key(idx)))
					save := typecheck.Stmt(ir.NewAssignStmt(pos, tmp, load))
					n.SetOp(ir.OAS2)
					ok := typecheck.Expr(ir.NewBinaryExpr(pos, ir.ONE, tmp, ir.NewNilExpr(pos, tmp.Type())))
					n.Rhs = ir.Nodes{tmp, ok}
					return ir.NewBlockStmt(pos, ir.Nodes{save, n})
				}
				if storage.Type().IsStruct() {
					word, ok, read := readRecord(pos, storage, mapKey(m.key(idx)))
					n.SetOp(ir.OAS2)
					n.Rhs = ir.Nodes{ownership.UnpackScalar(word, idx.Type()), ok}
					return ir.NewBlockStmt(pos, ir.Nodes{read, n})
				}
				slot := boolMapSlot(pos, storage, byteindex(m.key(idx)))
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
				if n.Type().IsPtr() {
					return pointerRecordCall(pos, "Load", storage, n.X.Type(), mapKey(m.edit(n.Index)))
				}
				if storage.Type().IsStruct() {
					word, _, read := readRecord(pos, storage, mapKey(m.edit(n.Index)))
					return ir.InitExpr(ir.Nodes{read}, ownership.UnpackScalar(word, n.Type()))
				}
				slot := boolMapSlot(pos, storage, byteindex(m.edit(n.Index)))
				return typecheck.DotField(pos, slot, 0)
			}
		}
	case *ir.CallExpr:
		if n.Op() == ir.ODELETE {
			if storage := m.storage(n.Args[0]); storage != nil {
				if t := n.Args[0].Type(); t.Elem().IsPtr() {
					return pointerRecordCall(pos, "Delete", storage, t, mapKey(m.edit(n.Args[1])))
				}
				if storage.Type().IsStruct() {
					return recordCall(pos, "Delete", storage, n.Args[0].Type().Key(), mapKey(m.edit(n.Args[1])))
				}
				slot := boolMapSlot(pos, storage, byteindex(m.edit(n.Args[1])))
				return typecheck.Stmt(ir.NewAssignStmt(pos, slot, nil))
			}
		}
	case *ir.UnaryExpr:
		if storage := m.storage(n.X); storage != nil {
			switch n.Op() {
			case ir.OCLEAR:
				if t := n.X.Type(); t.Elem().IsPtr() {
					return pointerRecordCall(pos, "Clear", storage, t)
				}
				if storage.Type().IsStruct() {
					return recordCall(pos, "Clear", storage, n.X.Type().Key())
				}
				return typecheck.Stmt(ir.NewAssignStmt(pos, storage, nil))
			case ir.OLEN:
				if storage.Type().IsStruct() {
					return typecheck.Conv(typecheck.DotField(pos, storage, 1), types.Types[types.TINT])
				}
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
func (m localMaps) key(idx *ir.IndexExpr) ir.Node {
	init := ir.TakeInit(idx)
	m.editList(init)
	return ir.InitExpr(init, m.edit(idx.Index))
}

func (m localMaps) store(as ir.Node, idx *ir.IndexExpr, rhs ir.Node) ir.Node {
	pos := as.Pos()
	storage := m.storage(idx.X)
	if idx.Type().IsPtr() {
		return pointerRecordCall(pos, "Store", storage, idx.X.Type(), mapKey(m.key(idx)), m.edit(rhs))
	}
	if storage.Type().IsStruct() {
		return m.storeRecord(as, idx, rhs, storage)
	}
	key := typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TINT])
	save := typecheck.Stmt(ir.NewAssignStmt(pos, key, byteindex(m.key(idx))))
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

// The pointee size comes from the map's static element type. No source
// expression supplies the allocation size or a raw payload address.
func pointerRecordCall(pos src.XPos, op string, record *ir.Name, t *types.Type, args ...ir.Node) ir.Node {
	name := "ownershipIntPointerMap" + op
	if t.Key().IsString() {
		name = "ownershipStringPointerMap" + op
		if op == "Store" {
			args = append(args, ir.NewBool(pos, args[0].Op() == ir.OLITERAL))
		}
	}
	typesArgs := []*types.Type{record.Type()}
	elem := t.Elem().Elem()
	if op == "Load" || op == "Store" {
		typesArgs = append(typesArgs, elem)
	}
	if op != "Load" {
		args = append(args, ir.NewUintptr(pos, elem.Size()))
	}
	fn := typecheck.LookupRuntime(name, typesArgs...)
	return typecheck.Call(pos, fn, append([]ir.Node{typecheck.NodAddr(record)}, args...), false)
}
