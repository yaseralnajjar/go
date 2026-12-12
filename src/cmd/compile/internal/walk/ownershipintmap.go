// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package walk

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func mapWord(n ir.Node) ir.Node {
	if n.Type().IsBoolean() {
		n = byteindex(n)
	}
	return typecheck.Conv(n, types.Types[types.TUINT64])
}

func mapScalar(word ir.Node, t *types.Type) ir.Node {
	if t.IsBoolean() {
		word = typecheck.Expr(ir.NewBinaryExpr(word.Pos(), ir.ONE, word, ir.NewInt(word.Pos(), 0)))
	}
	return typecheck.Conv(word, t)
}

func intMapCall(pos src.XPos, name string, m *ir.Name, args ...ir.Node) ir.Node {
	fn := typecheck.LookupRuntime(name, m.Type())
	return typecheck.Call(pos, fn, append([]ir.Node{typecheck.NodAddr(m)}, args...), false)
}

func readIntMap(pos src.XPos, record *ir.Name, key ir.Node) (word, ok *ir.Name, read ir.Node) {
	word = typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TUINT64])
	ok = typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TBOOL])
	load := intMapCall(pos, "ownershipIntMapLoad", record, key)
	read = typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{word, ok}, ir.Nodes{load}))
	return
}

// order has already sequenced calls and receives in the operands. Keep the
// key in one temporary for compound assignments. No entry address escapes.
func (m localMaps) integerMapStore(as ir.Node, idx *ir.IndexExpr, rhs ir.Node, record *ir.Name) ir.Node {
	pos := as.Pos()
	key := typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TUINT64])
	list := ir.Nodes{typecheck.Stmt(ir.NewAssignStmt(pos, key, mapWord(m.key(idx))))}
	value := m.edit(rhs)
	if op, ok := as.(*ir.AssignOpStmt); ok {
		old, _, read := readIntMap(pos, record, key)
		list = append(list, read)
		value = typecheck.Expr(ir.NewBinaryExpr(pos, op.AsOp, mapScalar(old, idx.Type()), value))
	}
	list = append(list, intMapCall(pos, "ownershipIntMapStore", record, key, mapWord(value)))
	return ir.NewBlockStmt(pos, list)
}
