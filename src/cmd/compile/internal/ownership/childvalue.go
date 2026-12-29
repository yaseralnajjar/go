// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Child snapshots use one word per scalar leaf in declaration order.
// Padding and pointers never cross the scheduler boundary.
func childValue(t *types.Type) bool {
	return scalar(t) || smallAggregate(t) && wordFields(t)
}

func childWords(params []*types.Field) int {
	var count int
	for _, p := range params {
		if !p.Type.IsChan() {
			if !childValue(p.Type) {
				return -1
			}
			count += childWidth(p.Type)
		}
	}
	return count
}

func childWidth(t *types.Type) int {
	if t.IsArray() {
		return int(t.NumElem()) * childWidth(t.Elem())
	}
	if t.IsStruct() {
		var n int
		for _, f := range t.Fields() {
			n += childWidth(f.Type)
		}
		return n
	}
	return 1
}

// childTarget has excluded addresses, writes and non-name aggregates.
// Preserve the order of scalar arguments, which may themselves be calls.
func packChild(dst ir.Nodes, v ir.Node) ir.Nodes {
	pos, t := v.Pos(), v.Type()
	if scalar(t) {
		return append(dst, PackScalar(v))
	}
	if t.IsArray() {
		for i := range t.NumElem() {
			x := ir.NewIndexExpr(pos, ir.DeepCopy(pos, v), ir.NewInt(pos, i))
			x.SetBounded(true)
			dst = packChild(dst, typecheck.Expr(x))
		}
	} else {
		for _, f := range t.Fields() {
			x := ir.NewSelectorExpr(pos, ir.OXDOT, ir.DeepCopy(pos, v), f.Sym)
			dst = packChild(dst, typecheck.Expr(x))
		}
	}
	return dst
}

type childReader struct {
	index, count int
}

func (r *childReader) read(pos src.XPos, t *types.Type) ir.Node {
	if scalar(t) {
		args := ir.Nodes{ir.NewInt(pos, int64(r.index)), ir.NewInt(pos, int64(r.count))}
		r.index++
		word := typecheck.Call(pos, typecheck.LookupRuntime("ownershipChildArg"), args, false)
		return UnpackScalar(word, t)
	}
	var values ir.Nodes
	if t.IsArray() {
		for range t.NumElem() {
			values.Append(r.read(pos, t.Elem()))
		}
	} else {
		for _, f := range t.Fields() {
			values.Append(ir.NewStructKeyExpr(pos, f, r.read(pos, f.Type)))
		}
	}
	return typecheck.Expr(ir.NewCompLitExpr(pos, ir.OCOMPLIT, t, values))
}

// Independently check the assembled argument. Require a dense tree of
// exact field keys and one ordered, arity-checked read at each leaf.
func (r *childReader) valid(n ir.Node, t *types.Type) bool {
	if n == nil || len(n.Init()) != 0 || !types.IdenticalStrict(n.Type(), t) {
		return false
	}
	if scalar(t) {
		r.index++
		return validChildArg(n, t, r.index-1, r.count)
	}
	lit, ok := n.(*ir.CompLitExpr)
	if !ok || lit.Prealloc != nil || lit.RType != nil {
		return false
	}
	if t.IsArray() {
		if lit.Op() != ir.OARRAYLIT || int64(len(lit.List)) != t.NumElem() {
			return false
		}
		for _, v := range lit.List {
			if !r.valid(v, t.Elem()) {
				return false
			}
		}
		return true
	}
	if !t.IsStruct() || lit.Op() != ir.OSTRUCTLIT || len(lit.List) != t.NumFields() {
		return false
	}
	for i, v := range lit.List {
		key, ok := v.(*ir.StructKeyExpr)
		if !ok || key.Field != t.Field(i) || len(key.Init()) != 0 || !r.valid(key.Value, key.Field.Type) {
			return false
		}
	}
	return true
}

// Check source projections by byte interval, independent of the selector
// and index expressions emitted while packing. Distinct leaves of equal
// type still have distinct positions, including across nested arrays.
func validChildFields(words ir.Nodes, root *ir.Name, t *types.Type, off int64) bool {
	if t.IsArray() {
		for i := range t.NumElem() {
			n := childWidth(t.Elem())
			if !validChildFields(words[:n], root, t.Elem(), off+i*t.Elem().Size()) {
				return false
			}
			words = words[n:]
		}
		return len(words) == 0
	}
	if t.IsStruct() {
		for _, f := range t.Fields() {
			n := childWidth(f.Type)
			if !validChildFields(words[:n], root, f.Type, off+f.Offset) {
				return false
			}
			words = words[n:]
		}
		return len(words) == 0
	}
	if len(words) != 1 {
		return false
	}
	word := words[0]
	v := word
	switch t.Kind() {
	case types.TBOOL:
		v = childConversion(word)
		if v != nil {
			v = childConversion(v)
		}
	case types.TFLOAT32, types.TFLOAT64:
		name := "ownershipFloat32Bits"
		if t.Kind() == types.TFLOAT64 {
			name = "ownershipFloat64Bits"
		}
		v = childOperand(word, name)
		if v != nil && t != types.Types[t.Kind()] {
			v = childConversion(v)
		}
	default:
		if t != types.Types[types.TUINT64] {
			v = childConversion(word)
		}
	}
	if v == nil || !types.IdenticalStrict(v.Type(), t) || !childWord(word, v) {
		return false
	}
	l := projectionRange(v, root)
	return l.root == root && l.lo == off && l.hi == off+t.Size()
}
