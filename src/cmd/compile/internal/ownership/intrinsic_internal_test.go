// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// The back end selects the operation by symbol. Keep its answer
// independent of the argument, result and hidden operands under test.
func TestDirectConversion(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("intrinsic.test", "test")
	param := types.NewField(pos, nil, types.Types[types.TBOOL])
	result := types.NewField(pos, nil, types.Types[types.TUINT8])
	sig := types.NewSignature(nil, []*types.Field{param}, []*types.Field{result})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("convert"), sig)
	other := ir.NewFunc(pos, pos, pkg.Lookup("other"), sig)
	input := ir.NewNameAt(pos, pkg.Lookup("b"), param.Type)
	wrong := ir.NewNameAt(pos, pkg.Lookup("u"), result.Type)
	old := ir.IsIntrinsicCall
	defer func() { ir.IsIntrinsicCall = old }()
	for mask := range 1 << 11 {
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{input})
		call.SetType(result.Type)
		ir.IsIntrinsicCall = func(n *ir.CallExpr) bool { return mask&1 == 0 && n == call }
		if mask&2 != 0 {
			call.GoDefer = true
		}
		if mask&4 != 0 {
			call.DeferAt = wrong
		}
		if mask&8 != 0 {
			call.IsDDD = true
		}
		if mask&16 != 0 {
			call.RType = fn.Nname
		}
		if mask&32 != 0 {
			call.KeepAlive = []*ir.Name{fn.Nname}
		}
		if mask&64 != 0 {
			call.Args[0] = wrong
		}
		if mask&128 != 0 {
			call.Args = nil
		}
		if mask&256 != 0 {
			call.SetType(param.Type)
		}
		if mask&512 != 0 {
			call.Fun = other.Nname
		}
		if mask&1024 != 0 {
			call.SetOp(ir.OCALLINTER)
		}
		if directConversion(fn, fn.Nname, call) != (mask == 0) || directConversion(fn, other.Nname, call) {
			t.Fatalf("conversion with changes %#x", mask)
		}
	}
}
