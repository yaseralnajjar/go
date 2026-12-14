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
)

// Keep the original loop and its branch targets. A record map iterates
// over the entry count, advancing one cursor before the user body. A
// bool map instead checks the presence bit of each of its two slots.
func (m localMaps) rangeMap(n *ir.RangeStmt, storage *ir.Name) ir.Node {
	pos := n.Pos()
	m.editList(n.Body)
	t := n.X.Type()
	key, value := n.Key, n.Value
	n.Key, n.Value, n.RType, n.Def = nil, nil, nil, false
	var prefix ir.Nodes
	bind := func(dst, src ir.Node) {
		if dst == nil || ir.IsBlank(dst) {
			return
		}
		x, ok := dst.(*ir.Name)
		if !ok || x.Addrtaken() || x.Esc() == ir.EscHeap || !types.Identical(x.Type(), src.Type()) {
			base.ErrorfAt(pos, 0, "ownership: changed map iteration variable after ordering")
			return
		}
		as := ir.NewAssignStmt(pos, x, src)
		as.Def = true
		x.Defn = as
		prefix.Append(typecheck.Stmt(as))
	}
	if storage.Type().IsArray() {
		i := typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TINT])
		n.X = typecheck.Conv(ir.NewInt(pos, 2), i.Type())
		n.Key = i
		slot := boolMapSlot(pos, storage, i)
		absent := ir.NewUnaryExpr(pos, ir.ONOT, typecheck.DotField(pos, slot, 1))
		skip := ir.NewBranchStmt(pos, ir.OCONTINUE, nil)
		prefix.Append(typecheck.Stmt(ir.NewIfStmt(pos, absent, ir.Nodes{skip}, nil)))
		bind(key, ownership.UnpackScalar(i, t.Key()))
		bind(value, typecheck.DotField(pos, slot, 0))
	} else {
		n.X = typecheck.Conv(typecheck.DotField(pos, storage, 1), types.Types[types.TINT])
		if (key == nil || ir.IsBlank(key)) && (value == nil || ir.IsBlank(value)) {
			return n
		}
		cursor := typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TUINTPTR])
		n.PtrInit().Append(typecheck.Stmt(ir.NewAssignStmt(pos, cursor, nil)))
		kt := types.Types[types.TUINT64]
		if t.Key().IsString() {
			kt = types.Types[types.TSTRING]
		}
		k := typecheck.TempAt(pos, ir.CurFunc, kt)
		v := typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TUINT64])
		next := recordCall(pos, "Next", storage, t.Key(), cursor)
		prefix.Append(typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{cursor, k, v}, ir.Nodes{next})))
		if t.Key().IsString() {
			bind(key, typecheck.Conv(k, t.Key()))
		} else {
			bind(key, ownership.UnpackScalar(k, t.Key()))
		}
		if value != nil && !ir.IsBlank(value) {
			if t.Elem().IsPtr() {
				// The scalar index stores one-based slot IDs, never pointers.
				fn := typecheck.LookupRuntime("ownershipPointerMapValue", storage.Type(), t.Elem().Elem())
				bind(value, typecheck.Call(pos, fn, ir.Nodes{typecheck.NodAddr(storage), v}, false))
			} else {
				bind(value, ownership.UnpackScalar(v, t.Elem()))
			}
		}
	}
	n.Body = append(prefix, n.Body...)
	return n
}
