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
	"internal/abi"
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
	if !ownership.CheckMapKeys(fn, names) {
		return
	}
	maps := make(localMaps, len(names))
	for _, p := range names {
		if p.Class != ir.PAUTO && (p.Class != ir.PPARAM || !ownership.BorrowableMapType(p.Type())) || p.Addrtaken() || p.Esc() == ir.EscHeap {
			base.ErrorfAt(p.Pos(), 0, "ownership: map storage must stay local")
			return
		}
		t := mapStorageType(p)
		if p.Class == ir.PPARAM {
			t = types.NewPtr(t)
		}
		local := typecheck.TempAt(p.Pos(), fn, t)
		if t.IsStruct() {
			local.SetAddrtaken(true)
			local.SetNonMergeable(true)
		}
		maps[p] = local
	}
	maps.editList(fn.Body)
	if len(typecheck.Target.OwnershipMapPins[fn]) != 0 {
		base.ErrorfAt(fn.Pos(), 0, "ownership: lost a stable map lookup during ordering")
		return
	}
	maps.lowerBorrows(fn)
}

func mapStorageType(p *ir.Name) *types.Type {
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
		return types.NewStruct(fields)
	}
	slot := types.NewStruct([]*types.Field{
		types.NewField(p.Pos(), typecheck.Lookup(".value"), p.Type().Elem()),
		types.NewField(p.Pos(), typecheck.Lookup(".present"), types.Types[types.TBOOL]),
	})
	return types.NewArray(slot, 2)
}

// A map occupies one pointer in the Go ABI. For a checked direct call
// this pointer addresses the owner's storage so growth and deletion
// remain visible on every exit.
func (m localMaps) lowerBorrows(fn *ir.Func) {
	var entry ir.Nodes
	for _, p := range typecheck.Target.OwnershipMaps[fn] {
		if p.Class != ir.PPARAM {
			continue
		}
		local := m[p]
		ptr := mapPointer(p, local.Type())
		entry.Append(typecheck.Stmt(ir.NewAssignStmt(p.Pos(), local, ptr)))
	}

	// No ordinary map header exists. Check every surviving operand,
	// including calls after order has sequenced the argument list.
	var allowed map[ir.Node]bool
	ir.VisitList(fn.Body, func(n ir.Node) {
		if call, ok := n.(*ir.CallExpr); ok {
			for _, a := range typecheck.Target.OwnershipMapArgs[call] {
				storage := m[a.Map]
				if storage == nil || !ownership.ValidMapArgument(fn, call, a) {
					base.ErrorfAt(call.Pos(), 0, "ownership: map borrow changed after checking")
					return
				}
				var addr ir.Node = storage
				if typecheck.Target.OwnershipNilMaps[a.Map] {
					addr = zeroMapAddr(call.Pos(), storage.Type())
				} else if a.Map.Class == ir.PAUTO {
					storage.SetAddrtaken(true)
					storage.SetNonMergeable(true)
					addr = typecheck.NodAddr(storage)
				}
				t := a.Target.Type().Param(a.Index).Type
				arg := mapPointer(addr, t)
				call.Args[a.Index] = arg
				if allowed == nil {
					allowed = make(map[ir.Node]bool)
				}
				allowed[arg] = true
			}
		}
		if n.Type() != nil && n.Type().IsMap() && !allowed[n] {
			base.ErrorfAt(n.Pos(), 0, "ownership: unsupported use of local map after ordering")
		}
	})
	fn.Body = append(entry, fn.Body...)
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

func (m localMaps) storage(n ir.Node) ir.Node {
	p, _ := n.(*ir.Name)
	local := m[p]
	if local == nil {
		return nil
	}
	if p.Class == ir.PPARAM {
		return typecheck.Expr(ir.NewStarExpr(p.Pos(), local))
	}
	return local
}

// The original borrowing edge has been checked but ordering may have
// introduced new operations. Recheck each retained key before replacing
// the source map with its private descriptor.
func (m localMaps) mutable(n, key ir.Node) bool {
	p, ok := n.(*ir.Name)
	if !ok || m[p] == nil {
		return false
	}
	if !ownership.ValidMapWrite(p, key) {
		base.ErrorfAt(n.Pos(), 0, "ownership: unverified pointer-key map write after ordering")
		return false
	}
	return true
}

func boolMapSlot(pos src.XPos, storage ir.Node, index ir.Node) ir.Node {
	slot := ir.NewIndexExpr(pos, storage, index)
	slot.SetBounded(true) // index is a converted bool or one of the constants 0 and 1
	return typecheck.Expr(slot)
}

// The zero descriptor is read-only. Its address distinguishes a nil
// argument from an initialized empty table without adding an ABI word.
func zeroMapAddr(pos src.XPos, t *types.Type) ir.Node {
	if t.Size() <= 0 || t.Size() > abi.ZeroValSize {
		base.FatalfAt(pos, "invalid ownership map descriptor size %d", t.Size())
	}
	return typecheck.NodAddr(typecheck.Expr(ir.NewLinksymExpr(pos, ir.Syms.ZeroVal, t)))
}

func (m localMaps) replace(n ir.Node) ir.Node {
	pos := n.Pos()
	switch n := n.(type) {
	case *ir.BinaryExpr:
		if n.Op() != ir.OEQ && n.Op() != ir.ONE {
			break
		}
		x, y := n.X, n.Y
		if ir.IsNil(x) {
			x, y = y, x
		}
		if p, ok := x.(*ir.Name); ok && m[p] != nil && ir.IsNil(y) && len(y.Init()) == 0 {
			if p.Class == ir.PPARAM {
				ptr := m[p]
				n.X, n.Y = ptr, zeroMapAddr(pos, ptr.Type().Elem())
				return n
			}
			return typecheck.Conv(ir.NewBool(pos, (n.Op() == ir.OEQ) == typecheck.Target.OwnershipNilMaps[p]), n.Type())
		}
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
		if p, ok := n.X.(*ir.Name); ok && p.Class == ir.PAUTO && m[p] != nil {
			storage := m.storage(n.X)
			if p, ok := n.X.(*ir.Name); ok && typecheck.Target.OwnershipNilMaps[p] && (n.Y == nil || ir.IsNil(n.Y) && len(n.Y.Init()) == 0) {
				return typecheck.Stmt(ir.NewAssignStmt(pos, storage, nil))
			}
			if mk, ok := n.Y.(*ir.MakeExpr); ok && mk.Op() == ir.OMAKEMAP &&
				mk.Esc() == ir.EscNone && len(mk.Init()) == 0 && mk.Len != nil && len(mk.Len.Init()) == 0 && ir.IsZero(mk.Len) {
				return typecheck.Stmt(ir.NewAssignStmt(pos, storage, nil))
			}
		}
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEXMAP && m.mutable(idx.X, idx.Index) {
			return m.store(n, idx, n.Y)
		}
	case *ir.AssignOpStmt:
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEXMAP && m.mutable(idx.X, idx.Index) {
			return m.store(n, idx, n.Y)
		}
	case *ir.AssignListStmt:
		if n.Op() == ir.OAS2MAPR {
			idx := n.Rhs[0].(*ir.IndexExpr)
			if storage := m.storage(idx.X); storage != nil {
				if idx.Type().IsPtr() {
					tmp := typecheck.TempAt(pos, ir.CurFunc, idx.Type())
					load := m.pointerLoad(idx, storage)
					save := typecheck.Stmt(ir.NewAssignStmt(pos, tmp, load))
					n.SetOp(ir.OAS2)
					ok := typecheck.Expr(ir.NewBinaryExpr(pos, ir.ONE, tmp, ir.NewNilExpr(pos, tmp.Type())))
					n.Rhs = ir.Nodes{tmp, ok}
					return ir.NewBlockStmt(pos, ir.Nodes{save, n})
				}
				if storage.Type().IsStruct() {
					word, ok, read := readRecord(pos, storage, mapKey(idx.X, m.key(idx)))
					n.SetOp(ir.OAS2)
					n.Rhs = ir.Nodes{ownership.UnpackWord(word, idx.Type()), ok}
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
					return m.pointerLoad(n, storage)
				}
				if storage.Type().IsStruct() {
					word, _, read := readRecord(pos, storage, mapKey(n.X, m.edit(n.Index)))
					value := ownership.UnpackWord(word, n.Type())
					if n.Type().IsArray() || n.Type().IsStruct() && !ownership.EmptyStruct(n.Type()) {
						// walk can expand a literal assignment field by field.
						// Sequence the load before that expansion, keeping the
						// initializer on the result, not the composite literal.
						tmp := typecheck.TempAt(pos, ir.CurFunc, n.Type())
						save := typecheck.Stmt(ir.NewAssignStmt(pos, tmp, value))
						return ir.InitExpr(ir.Nodes{read, save}, tmp)
					}
					return ir.InitExpr(ir.Nodes{read}, value)
				}
				slot := boolMapSlot(pos, storage, byteindex(m.edit(n.Index)))
				return typecheck.DotField(pos, slot, 0)
			}
		}
	case *ir.CallExpr:
		if n.Op() == ir.ODELETE {
			if m.mutable(n.Args[0], nil) {
				storage := m.storage(n.Args[0])
				if t := n.Args[0].Type(); t.Elem().IsPtr() {
					return pointerRecordCall(pos, "Delete", storage, t, mapKey(n.Args[0], m.edit(n.Args[1])))
				}
				if storage.Type().IsStruct() {
					return recordCall(pos, "Delete", storage, n.Args[0].Type().Key(), mapKey(n.Args[0], m.edit(n.Args[1])))
				}
				slot := boolMapSlot(pos, storage, byteindex(m.edit(n.Args[1])))
				return typecheck.Stmt(ir.NewAssignStmt(pos, slot, nil))
			}
		}
	case *ir.UnaryExpr:
		if storage := m.storage(n.X); storage != nil {
			switch n.Op() {
			case ir.OCLEAR:
				if !m.mutable(n.X, nil) {
					break
				}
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
		return pointerRecordCall(pos, "Store", storage, idx.X.Type(), mapKey(idx.X, m.key(idx)), m.edit(rhs))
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

// A loan crossing a possible insertion must not point inside the
// relocatable slot array. Consume the proof at the exact ordered lookup.
func (m localMaps) pointerLoad(idx *ir.IndexExpr, storage ir.Node) ir.Node {
	op := "Load"
	pins := typecheck.Target.OwnershipMapPins[ir.CurFunc]
	if pin, ok := pins[idx]; ok {
		if pin.Table != idx.X || idx.Assigned {
			base.ErrorfAt(idx.Pos(), 0, "ownership: stable map lookup changed during ordering")
		}
		delete(pins, idx)
		op = "Pin"
	}
	return pointerRecordCall(idx.Pos(), op, storage, idx.X.Type(), mapKey(idx.X, m.key(idx)))
}

// The pointee size comes from the map's static element type. No source
// expression supplies the allocation size or a raw payload address.
func pointerRecordCall(pos src.XPos, op string, record ir.Node, t *types.Type, args ...ir.Node) ir.Node {
	name := "ownershipIntPointerMap" + op
	if t.Key().IsString() {
		name = "ownershipStringPointerMap" + op
		if op == "Store" {
			args = append(args, ir.NewBool(pos, ownership.PermanentMapKey(args[0])))
		}
	}
	typesArgs := []*types.Type{record.Type()}
	elem := t.Elem().Elem()
	if op == "Load" || op == "Pin" || op == "Store" {
		typesArgs = append(typesArgs, elem)
	}
	if op != "Load" {
		args = append(args, ir.NewUintptr(pos, elem.Size()))
	}
	fn := typecheck.LookupRuntime(name, typesArgs...)
	return typecheck.Call(pos, fn, append([]ir.Node{typecheck.NodAddr(record)}, args...), false)
}

// Convert between a map word and its private representation only at
// the two ends of a verified call. Both types are pointer-shaped.
func mapPointer(n ir.Node, t *types.Type) ir.Node {
	ptr := typecheck.ConvNop(n, types.Types[types.TUNSAFEPTR])
	return typecheck.ConvNop(ptr, t)
}
