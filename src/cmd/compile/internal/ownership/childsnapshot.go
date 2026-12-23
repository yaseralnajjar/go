// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
	"go/token"
)

// Snapshot values at the go statement, in their original
// order. The channel arguments are unchanged names and have no effects.
// The runtime receives only values, even when an operand reads an owner.
func (c *checker) spawnChild(edge childSite, index childIndex) ir.Node {
	pos := edge.stmt.Pos()
	word := types.Types[types.TUINT64]
	values := [2]ir.Node{ir.NewZero(pos, word), ir.NewZero(pos, word)}
	var words ir.Nodes
	if edge.snapshot {
		for _, arg := range edge.stmt.Call.(*ir.CallExpr).Args {
			if arg.Type().IsChan() {
				continue
			}
			if !childValue(arg.Type()) {
				reject(arg, "child snapshot requires scalar or pointer-free record arguments")
				return edge.stmt
			}
			c.copyOperand(arg)
			words = packChild(words, arg)
		}
	}
	count := len(words)
	inline := copy(values[:], words)
	extra := words[inline:]
	// Pass the remaining words as one nonescaping literal. The
	// runtime copies them before the parent can be suspended.
	typ := types.NewSlice(word)
	var tail ir.Node = ir.NewNilExpr(pos, typ)
	if len(extra) != 0 {
		tail = typecheck.Expr(ir.NewCompLitExpr(pos, ir.OCOMPLIT, typ, extra))
	}
	return c.workerGuard(pos, "ownershipSpawnChild", ir.NewInt(pos, edge.tag), index.ordinal(pos), ir.NewInt(pos, int64(count)), values[0], values[1], ir.NewBool(pos, false), tail)
}

// After auditing every guard, follow only paths that end at the
// function exit. A loop backedge, fallthrough, pending cleanup or
// another statement keeps the ordinary yield. The scheduler can
// publish a final child directly when the parent returns.
func markTerminalChildren(body ir.Nodes) {
	if len(body) == 0 {
		return
	}
	switch last := body[len(body)-1].(type) {
	case *ir.BlockStmt:
		markTerminalChildren(last.List)
	case *ir.SwitchStmt:
		for _, clause := range last.Cases {
			markTerminalChildren(clause.Body)
		}
	case *ir.IfStmt:
		if borrowRuntimeCall(last.Cond) != "ownershipSpawnChild" {
			markTerminalChildren(last.Body)
			markTerminalChildren(last.Else)
			return
		}
		if len(last.Body) == 1 { // Only the cancellation return.
			call := last.Cond.(*ir.CallExpr)
			end := ir.NewBool(call.Pos(), true)
			end.SetType(types.Types[types.TBOOL])
			call.Args[5] = end
		}
	}
}

// Only a nil slice or a fresh, dense literal can supply extra words.
// A slice variable could retain an alias into an unrelated allocation.
func childTail(tail ir.Node) (ir.Nodes, bool) {
	if tail == nil || len(tail.Init()) != 0 || !types.IdenticalStrict(tail.Type(), types.NewSlice(types.Types[types.TUINT64])) {
		return nil, false
	}
	if ir.IsNil(tail) {
		return nil, true
	}
	lit, ok := tail.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSLICELIT || lit.Prealloc != nil || lit.RType != nil || len(lit.List) == 0 || lit.Len != int64(len(lit.List)) {
		return nil, false
	}
	for _, arg := range lit.List {
		if arg == nil || len(arg.Init()) != 0 || arg.Type() != types.Types[types.TUINT64] {
			return nil, false
		}
	}
	return lit.List, true
}

// Check the actual data operands against the original go statement.
// Constants may have been folded while converting to the ABI word.
func validChildWords(args ir.Nodes, edge childSite) bool {
	if len(args) != 5 {
		return false
	}
	tail, ok := childTail(args[4])
	if !ok {
		return false
	}
	count := 0
	if edge.snapshot {
		if edge.stmt == nil {
			return false
		}
		call, ok := edge.stmt.Call.(*ir.CallExpr)
		if !ok {
			return false
		}
		words := append(ir.Nodes{args[1], args[2]}, tail...)
		for _, v := range call.Args {
			if v.Type().IsChan() {
				continue
			}
			if !childValue(v.Type()) {
				return false
			}
			width := childWidth(v.Type())
			if width > len(words)-count {
				return false
			}
			if scalar(v.Type()) {
				if !childWord(words[count], v) {
					return false
				}
			} else {
				x, ok := v.(*ir.Name)
				if !ok || x.Class != ir.PPARAM || x.Addrtaken() || !validChildFields(words[count:count+width], x, x.Type(), 0) {
					return false
				}
			}
			count += width
		}
		if count == 0 && (edge.target == nil || edge.target.Func == nil || len(call.Args) == 0 || len(workerHandles(edge.target.Func)) != len(call.Args)) {
			return false
		}
	}
	if len(args[0].Init()) != 0 || args[0].Type() != types.Types[types.TINT] || bound(args[0], -1) != int64(count) {
		return false
	}
	if len(tail) != max(0, count-2) {
		return false
	}
	for _, v := range args[1+min(count, 2) : 3] {
		if len(v.Init()) != 0 || v.Type() != types.Types[types.TUINT64] || bound(v, -1) != 0 {
			return false
		}
	}
	return true
}

func childWord(v, arg ir.Node) bool {
	if len(v.Init()) != 0 || v.Type() != types.Types[types.TUINT64] || len(arg.Init()) != 0 {
		return false
	}
	switch arg.Type().Kind() {
	case types.TBOOL:
		conv, ok := v.(*ir.ConvExpr)
		if !ok || conv.Op() != ir.OCONV || conv.X.Type() != types.Types[types.TUINT8] || len(conv.X.Init()) != 0 {
			return false
		}
		bit, ok := conv.X.(*ir.ConvExpr)
		return ok && bit.Op() == ir.OCONV && bit.X == arg
	case types.TFLOAT32, types.TFLOAT64:
		name := "ownershipFloat32Bits"
		if arg.Type().Kind() == types.TFLOAT64 {
			name = "ownershipFloat64Bits"
		}
		x := childOperand(v, name)
		if x == nil || x.Type() != types.Types[arg.Type().Kind()] {
			return false
		}
		if x.Op() == ir.OLITERAL && arg.Op() == ir.OLITERAL {
			return constant.Compare(x.Val(), token.EQL, arg.Val())
		}
		return x == arg || childConversion(x) == arg
	}
	if v == arg {
		return true
	}
	if conv, ok := v.(*ir.ConvExpr); ok {
		return (conv.Op() == ir.OCONV || conv.Op() == ir.OCONVNOP && arg.Type().Size() == 8) && conv.X == arg
	}
	if v.Op() != ir.OLITERAL || arg.Op() != ir.OLITERAL {
		return false
	}
	if arg.Type().IsSigned() {
		return ir.Uint64Val(v) == uint64(ir.Int64Val(arg))
	}
	return ir.Uint64Val(v) == ir.Uint64Val(arg)
}

// Look through exactly one scalar conversion or a single checked
// runtime call. No auxiliary statement can run while reading a slot.
func childConversion(v ir.Node) ir.Node {
	conv, ok := v.(*ir.ConvExpr)
	if !ok || len(conv.Init()) != 0 || conv.Op() != ir.OCONV && (conv.Op() != ir.OCONVNOP || conv.X.Type().Size() != v.Type().Size()) {
		return nil
	}
	return conv.X
}

func childOperand(v ir.Node, name string) ir.Node {
	call, ok := v.(*ir.CallExpr)
	if !ok || borrowRuntimeCall(call) != name || len(call.Args) != 1 || len(call.Init()) != 0 ||
		call.GoDefer || call.IsDDD || call.RType != nil || call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Args[0].Init()) != 0 {
		return nil
	}
	return call.Args[0]
}

// Check the inverse conversion at the exact argument position. The
// adapter can only obtain values from its own slot, once per parameter.
func validChildArg(v ir.Node, typ *types.Type, index, count int) bool {
	if !scalar(typ) || index < 0 || index >= count || !types.IdenticalStrict(v.Type(), typ) || len(v.Init()) != 0 {
		return false
	}
	switch typ.Kind() {
	case types.TBOOL:
		// The conversion of a comparison to a declared boolean may
		// still be explicit, even when the destination is bool.
		if v.Op() != ir.ONE {
			v = childConversion(v)
		}
		test, ok := v.(*ir.BinaryExpr)
		if !ok || test.Op() != ir.ONE || !test.Type().IsBoolean() || len(test.Init()) != 0 || test.RType != nil ||
			len(test.Y.Init()) != 0 || bound(test.Y, -1) != 0 {
			return false
		}
		v = test.X
	case types.TFLOAT32, types.TFLOAT64:
		if typ != types.Types[typ.Kind()] {
			v = childConversion(v)
			if v == nil || v.Type() != types.Types[typ.Kind()] {
				return false
			}
		}
		name := "ownershipFloat32Value"
		if typ.Kind() == types.TFLOAT64 {
			name = "ownershipFloat64Value"
		}
		v = childOperand(v, name)
	default:
		if typ != types.Types[types.TUINT64] {
			v = childConversion(v)
		}
	}
	if v == nil || v.Type() != types.Types[types.TUINT64] {
		return false
	}
	call, ok := v.(*ir.CallExpr)
	if !ok || !frameOperation(call) || borrowRuntimeCall(call) != "ownershipChildArg" || len(call.Args) != 2 {
		return false
	}
	i, n := call.Args[0], call.Args[1]
	return i.Type() == types.Types[types.TINT] && n.Type() == types.Types[types.TINT] && integerLiteral(i, int64(index)) && integerLiteral(n, int64(count))
}
