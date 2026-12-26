// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// As in reflect.Value.Field, an unexported embedded field is read-only,
// but selecting an exported field through it restores the parent's
// permissions. An ordinary unexported field stays read-only throughout.
type reflectionAccess struct {
	addressable, sticky, embedded bool
}

func (a reflectionAccess) readOnly() bool { return a.sticky || a.embedded }
func (a reflectionAccess) writable() bool { return a.addressable && !a.readOnly() }

func (a reflectionAccess) selectField(f *types.Field) reflectionAccess {
	a.embedded = false
	if f.Sym == nil || !types.IsExported(f.Sym.Name) {
		if f.Embedded != 0 {
			a.embedded = true
		} else {
			a.sticky = true
		}
	}
	return a
}

// Only the address of a concrete local has a known non-nil, stable
// identity without evaluating an expression or extending a pointer loan.
// Captures and synchronization records require a separate sharing proof.
func (b reflectionBindings) localAddress(n ir.Node) *ir.Name {
	addr, ok := n.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 {
		return nil
	}
	x, ok := addr.X.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || !sourceName(ir.CurFunc, x) || b.captured.Has(x) ||
		x.Type().HasShape() || !packageField(x.Type()) {
		return nil
	}
	return x
}

// Emit a normal typed assignment. Aliases, synchronization, moves, and
// exceptional exits then see exactly the store they would see in Go code.
func (b reflectionBindings) store(fn *ir.Func, n ir.Node) ir.Node {
	call, ok := n.(*ir.CallExpr)
	if !ok {
		return nil
	}
	recv, name, args := reflectionMethod(n)
	if recv == nil || !reflectionType(recv.Type(), "Value") || call.Fun.Type().NumResults() != 0 {
		return nil
	}
	var src ir.Node
	switch name {
	case "SetZero":
		if len(args) != 0 {
			return nil
		}
	case "Set":
		if len(args) != 1 || !reflectionType(args[0].Type(), "Value") {
			return nil
		}
		q, ok := b.query(args[0])
		if !ok || q.input == nil || q.readOnly() {
			return nil
		}
		src = q.input
	case "SetInt", "SetUint", "SetBool", "SetFloat":
		if len(args) != 1 {
			return nil
		}
		src = args[0]
	default:
		return nil
	}
	if dst, ok := b.query(recv); ok {
		if !dst.writable() || dst.input == nil || !reflectStoreType(name, dst.typ, src) {
			return nil
		}
		return reflectAssignment(call, dst.input, src)
	}
	return b.indexedStore(fn, call, recv, name, src)
}

func reflectStoreType(name string, t *types.Type, src ir.Node) bool {
	switch name {
	case "SetZero":
		return packageField(t)
	case "Set":
		return packageField(t) && types.IdenticalStrict(t, src.Type())
	}
	return valueGetter(name[3:], t)
}

func reflectAssignment(call *ir.CallExpr, dst, src ir.Node) ir.Node {
	if src == nil {
		src = typecheck.Expr(ir.NewZero(call.Pos(), dst.Type()))
	} else {
		src = typecheck.Conv(src, dst.Type())
	}
	return typecheck.Stmt(ir.NewAssignStmt(call.Pos(), dst, src))
}

// For a proven iteration space each possible destination must permit
// the store. Stage the operand once, even for a heterogeneous record.
func (b reflectionBindings) indexedStore(fn *ir.Func, call *ir.CallExpr, recv ir.Node, name string, src ir.Node) ir.Node {
	x, method, args := reflectionMethod(recv)
	if method != "Field" || len(args) != 1 {
		return nil
	}
	index, ok := args[0].(*ir.Name)
	if !ok || len(index.Init()) != 0 || index.Type() != types.Types[types.TINT] {
		return nil
	}
	count := b.limits[index]
	q, ok := b.query(x)
	if !ok || !q.addressable || !q.typ.IsStruct() || count <= 0 || count > int64(q.typ.NumFields()) {
		return nil
	}
	for _, f := range q.typ.Fields()[:count] {
		if !q.selectField(f).writable() || !reflectStoreType(name, f.Type, src) {
			return nil
		}
	}
	pos := call.Pos()
	var body ir.Nodes
	if src != nil {
		tmp := typecheck.TempAt(pos, fn, src.Type())
		body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, tmp, src)))
		src = tmp
	}
	body.Append(fieldTree(pos, index, int(count), func(i int) ir.Node {
		dst := typecheck.DotField(pos, ir.DeepCopy(pos, q.input), i)
		return reflectAssignment(call, dst, src)
	}))
	return typecheck.Stmt(ir.NewBlockStmt(pos, body))
}
