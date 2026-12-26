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
func (m localMaps) rangeMap(n *ir.RangeStmt, storage ir.Node) ir.Node {
	pos := n.Pos()
	if dst := intMapCopyTarget(n); dst != nil {
		out := m.storage(dst)
		if out == nil {
			base.ErrorfAt(n.Pos(), 0, "ownership: missing map copy destination")
			return n
		}
		fn := typecheck.LookupRuntime("ownershipIntMapCopy", out.Type(), storage.Type())
		return typecheck.Call(n.Pos(), fn, ir.Nodes{typecheck.NodAddr(out), typecheck.NodAddr(storage)}, false)
	}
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
		if t.Key().IsPtr() {
			if key != nil && !ir.IsBlank(key) {
				base.ErrorfAt(pos, 0, "ownership: cannot reconstruct a pointer key")
				return n
			}
		} else if t.Key().IsString() {
			bind(key, typecheck.Conv(k, t.Key()))
		} else {
			bind(key, ownership.UnpackWord(k, t.Key()))
		}
		if value != nil && !ir.IsBlank(value) {
			if t.Elem().IsPtr() {
				// The scalar index stores one-based slot IDs, never pointers.
				fn := typecheck.LookupRuntime("ownershipPointerMapValue", storage.Type(), t.Elem().Elem())
				bind(value, typecheck.Call(pos, fn, ir.Nodes{typecheck.NodAddr(storage), v}, false))
			} else {
				bind(value, ownership.UnpackWord(v, t.Elem()))
			}
		}
	}
	n.Body = append(prefix, n.Body...)
	return n
}

// Recognize exactly for k, v := range src { dst[k] = v } before and
// after ordering. Range checking has established a shared source
// and exclusive destination. Integer and packed keys can copy
// the entire entry. Boolean maps use a separate two-slot layout.
func intMapCopyTarget(n *ir.RangeStmt) *ir.Name {
	t := n.X.Type()
	if !n.Def || n.Label != nil || len(n.Body) != 1 || t.Key().IsString() || t.Key().IsBoolean() || !ownership.ScalarMapType(t) {
		return nil
	}
	as, ok := n.Body[0].(*ir.AssignStmt)
	if !ok || as.Op() != ir.OAS || as.Def || len(as.Init()) != 0 || as.Y != n.Value {
		return nil
	}
	idx, ok := as.X.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEXMAP || len(idx.Init()) != 0 || idx.Index != n.Key || idx.X == n.X {
		return nil
	}
	for _, v := range []ir.Node{n.Key, n.Value} {
		x, ok := v.(*ir.Name)
		if !ok || x.Defn != n || x.Class != ir.PAUTO || x.Curfn != ir.CurFunc || x.Addrtaken() || x.Esc() == ir.EscHeap || x.IsClosureVar() || ir.IsBlank(x) {
			return nil
		}
	}
	d := idx.X.Type()
	if !d.IsMap() || !types.Identical(t.Key(), d.Key()) || !types.Identical(t.Elem(), d.Elem()) {
		return nil
	}
	dst, _ := idx.X.(*ir.Name)
	return dst
}
