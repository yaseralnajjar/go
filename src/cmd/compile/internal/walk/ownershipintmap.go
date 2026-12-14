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

// Integer keys use a canonical word. String keys stay intact so a hash
// collision cannot make distinct keys compare equal.
func mapKey(n ir.Node) ir.Node {
	if n.Type().IsString() {
		return typecheck.Conv(n, types.Types[types.TSTRING])
	}
	return mapWord(n)
}

func recordCall(pos src.XPos, op string, m *ir.Name, keyType *types.Type, args ...ir.Node) ir.Node {
	name := "ownershipIntMap" + op
	if keyType.IsString() {
		name = "ownershipStringMap" + op
	}
	fn := typecheck.LookupRuntime(name, m.Type())
	return typecheck.Call(pos, fn, append([]ir.Node{typecheck.NodAddr(m)}, args...), false)
}

func readRecord(pos src.XPos, record *ir.Name, key ir.Node) (word, ok *ir.Name, read ir.Node) {
	word = typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TUINT64])
	ok = typecheck.TempAt(pos, ir.CurFunc, types.Types[types.TBOOL])
	load := recordCall(pos, "Load", record, key.Type(), key)
	read = typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{word, ok}, ir.Nodes{load}))
	return
}

// order has already sequenced calls and receives in the operands. Keep the
// key in one temporary for compound assignments. No entry address escapes.
func (m localMaps) storeRecord(as ir.Node, idx *ir.IndexExpr, rhs ir.Node, record *ir.Name) ir.Node {
	pos := as.Pos()
	operand := mapKey(m.key(idx))
	key := typecheck.TempAt(pos, ir.CurFunc, operand.Type())
	list := ir.Nodes{typecheck.Stmt(ir.NewAssignStmt(pos, key, operand))}
	value := m.edit(rhs)
	if op, ok := as.(*ir.AssignOpStmt); ok {
		// An integer update only needs one search. Addition modulo 2^64
		// followed by truncation on load is the same as addition in the
		// narrower element type. Snapshot the delta before taking a slot.
		if key.Type().IsString() && (op.AsOp == ir.OADD || op.AsOp == ir.OSUB) {
			delta := typecheck.TempAt(pos, ir.CurFunc, idx.Type())
			list.Append(typecheck.Stmt(ir.NewAssignStmt(pos, delta, value)))
			word := mapWord(delta)
			if op.AsOp == ir.OSUB {
				word = typecheck.Expr(ir.NewUnaryExpr(pos, ir.ONEG, word))
			}
			list.Append(recordCall(pos, "Add", record, key.Type(), key, word, ir.NewBool(pos, operand.Op() == ir.OLITERAL)))
			return ir.NewBlockStmt(pos, list)
		}
		old, _, read := readRecord(pos, record, key)
		list = append(list, read)
		value = typecheck.Expr(ir.NewBinaryExpr(pos, op.AsOp, mapScalar(old, idx.Type()), value))
	}
	args := ir.Nodes{key, mapWord(value)}
	if key.Type().IsString() {
		args.Append(ir.NewBool(pos, operand.Op() == ir.OLITERAL))
	}
	list = append(list, recordCall(pos, "Store", record, key.Type(), args...))
	return ir.NewBlockStmt(pos, list)
}
