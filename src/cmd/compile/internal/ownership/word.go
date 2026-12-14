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
func UnpackScalar(word ir.Node, t *types.Type) ir.Node {
	pos := word.Pos()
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
