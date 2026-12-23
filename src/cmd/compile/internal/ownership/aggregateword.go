// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Queued values and map slots have one 64-bit data word. Require
// a known layout and scalar leaves. The encoding never reads padding,
// carries pointers or borrows storage from the original value.
func aggregateWord(t *types.Type) bool {
	return smallAggregate(t) && t.Size() <= 8 && wordFields(t)
}

func wordFields(t *types.Type) bool {
	// noder.Shapify preserves the underlying layout of arrays and
	// records. It can erase pointee types, but aggregateWord has
	// already excluded every layout containing a pointer.
	if t.Size() == 0 {
		return false
	}
	if t.IsArray() {
		return wordFields(t.Elem())
	}
	if !t.IsStruct() {
		return scalar(t)
	}
	if mutexType(t) || waitGroupType(t) || onceType(t) || atomicType(t) {
		return false
	}
	for _, f := range t.Fields() {
		if f.Sym == nil || f.Sym.IsBlank() || f.Embedded != 0 || !wordFields(f.Type) {
			return false
		}
	}
	return true
}

// PackWord evaluates the operand once before reading any fields.
// The caller handles empty payloads separately, including their effects.
func PackWord(fn *ir.Func, value ir.Node) ir.Node {
	if scalar(value.Type()) {
		return PackScalar(value)
	}
	pos := value.Pos()
	if !aggregateWord(value.Type()) {
		reject(value, "unsupported word payload")
		return ir.NewZero(pos, types.Types[types.TUINT64])
	}
	tmp := typecheck.TempAt(pos, fn, value.Type())
	save := typecheck.Stmt(ir.NewAssignStmt(pos, tmp, value))
	return ir.InitExpr(ir.Nodes{save}, packFields(tmp, 0))
}

// Mask before shifting a signed field into place and after shifting a
// boolean out. Otherwise sign extension or a neighboring nonzero field
// can change a different member of the record.
func fieldBits(word ir.Node, size int64) ir.Node {
	if size == 8 {
		return word
	}
	pos := word.Pos()
	mask := ir.NewInt(pos, 1<<(8*size)-1)
	return typecheck.Expr(ir.NewBinaryExpr(pos, ir.OAND, word, mask))
}

func packFields(v ir.Node, off int64) ir.Node {
	pos, t := v.Pos(), v.Type()
	if scalar(t) {
		word := fieldBits(PackScalar(v), t.Size())
		if off == 0 {
			return word
		}
		return typecheck.Expr(ir.NewBinaryExpr(pos, ir.OLSH, word, ir.NewInt(pos, 8*off)))
	}
	var word ir.Node
	add := func(x ir.Node, offset int64) {
		bits := packFields(typecheck.Expr(x), off+offset)
		if word == nil {
			word = bits
		} else {
			word = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OOR, word, bits))
		}
	}
	if t.IsArray() {
		for i := range t.NumElem() {
			add(ir.NewIndexExpr(pos, ir.DeepCopy(pos, v), ir.NewInt(pos, i)), i*t.Elem().Size())
		}
	} else {
		for _, f := range t.Fields() {
			add(ir.NewSelectorExpr(pos, ir.OXDOT, ir.DeepCopy(pos, v), f.Sym), f.Offset)
		}
	}
	return word
}

// UnpackWord reads only a saved result. A receive or lookup producing
// several fields must perform the operation once.
func UnpackWord(word *ir.Name, t *types.Type) ir.Node {
	if scalar(t) || EmptyStruct(t) {
		return UnpackScalar(word, t)
	}
	if !aggregateWord(t) {
		reject(word, "unsupported word result")
		return ir.NewZero(word.Pos(), t)
	}
	return unpackFields(word, t, 0)
}

func unpackFields(word *ir.Name, t *types.Type, off int64) ir.Node {
	pos := word.Pos()
	if scalar(t) {
		var v ir.Node = word
		if off != 0 {
			v = typecheck.Expr(ir.NewBinaryExpr(pos, ir.ORSH, word, ir.NewInt(pos, 8*off)))
		}
		return UnpackScalar(fieldBits(v, t.Size()), t)
	}
	var elts ir.Nodes
	if t.IsArray() {
		for i := range t.NumElem() {
			elts.Append(unpackFields(word, t.Elem(), off+i*t.Elem().Size()))
		}
	} else {
		for _, f := range t.Fields() {
			elts.Append(ir.NewStructKeyExpr(pos, f, unpackFields(word, f.Type, off+f.Offset)))
		}
	}
	return typecheck.Expr(ir.NewCompLitExpr(pos, ir.OCOMPLIT, t, elts))
}
