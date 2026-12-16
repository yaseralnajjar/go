// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// PackScalar converts a channel payload or map value to its storage
// word. Floating-point payloads preserve their entire representation.
func PackScalar(v ir.Node) ir.Node {
	pos := v.Pos()
	switch v.Type().Kind() {
	case types.TBOOL:
		conv := ir.NewConvExpr(pos, ir.OCONV, types.Types[types.TUINT8], v)
		conv.SetTypecheck(1)
		v = conv
	case types.TFLOAT32, types.TFLOAT64:
		name := "ownershipFloat32Bits"
		if v.Type().Kind() == types.TFLOAT64 {
			name = "ownershipFloat64Bits"
		}
		x := typecheck.Conv(v, types.Types[v.Type().Kind()])
		return typecheck.Call(pos, typecheck.LookupRuntime(name), ir.Nodes{x}, false)
	}
	return typecheck.Conv(v, types.Types[types.TUINT64])
}

// UnpackScalar reconstructs the declared type, including named types.
// For an empty payload the caller has already evaluated the operation.
func UnpackScalar(word ir.Node, t *types.Type) ir.Node {
	pos := word.Pos()
	if EmptyStruct(t) {
		return typecheck.Expr(ir.NewZero(pos, t))
	}
	switch t.Kind() {
	case types.TBOOL:
		word = typecheck.Expr(ir.NewBinaryExpr(pos, ir.ONE, word, ir.NewInt(pos, 0)))
	case types.TFLOAT32, types.TFLOAT64:
		name := "ownershipFloat32Value"
		if t.Kind() == types.TFLOAT64 {
			name = "ownershipFloat64Value"
		}
		word = typecheck.Call(pos, typecheck.LookupRuntime(name), ir.Nodes{word}, false)
	}
	return typecheck.Conv(word, t)
}

// EmptyStruct reports whether a channel signal or set member needs no payload.
func EmptyStruct(t *types.Type) bool { return t != nil && t.IsStruct() && t.NumFields() == 0 }

func wordValue(t *types.Type) bool { return scalar(t) || EmptyStruct(t) || aggregateWord(t) }

// Only a literal or a local name can be omitted from the packed word.
// Reject projections and calls even on losing select arms. Their
// evaluation could panic or have effects.
func (c *checker) wordOperand(v ir.Node) {
	if aggregateWord(v.Type()) {
		c.copyOperand(v)
		return
	}
	if !EmptyStruct(v.Type()) {
		c.value(v)
		return
	}
	// A select with a comma-ok receive can wrap the first result
	// temporary in a no-op conversion, even for a blank destination.
	if conv, ok := v.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVNOP && len(conv.Init()) == 0 && EmptyStruct(conv.X.Type()) {
		v = conv.X
	}
	if v.Op() == ir.ONAME {
		c.place(v)
		return
	}
	if !c.plainLiteral(v) {
		reject(v, "empty struct requires an empty literal or a local name")
	}
}

// localWord reports whether a scalar can be copied into a fresh local
// without ordering it with other expressions. Exclude aliases, calls
// and operations that can fail.
func localWord(v ir.Node) bool {
	if len(v.Init()) != 0 || !wordScalar(v.Type()) {
		return false
	}
	switch n := v.(type) {
	case *ir.BasicLit:
		return true
	case *ir.Name:
		return (n.Class == ir.PAUTO || n.Class == ir.PPARAM) && !n.Addrtaken() && !n.IsClosureVar()
	case *ir.BinaryExpr:
		switch n.Op() {
		case ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OOR, ir.OXOR:
			return localWord(n.X) && localWord(n.Y)
		}
	}
	return false
}
