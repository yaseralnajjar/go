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

// Starting with a properly ordered key, corrupt the source, conversion
// or surrounding frame. Only the original input and typed nil qualify.
func FuzzBorrowedMapKey(f *testing.F) {
	initReleaseTestTypes()
	f.Add(uint16(0))
	for i := range 16 {
		f.Add(uint16(1) << i)
	}
	pkg := types.NewPkg("map.identity", "identity")
	pos := src.NoXPos
	ptr := types.NewPtr(types.Types[types.TINT])
	raw := types.Types[types.TUNSAFEPTR]
	f.Fuzz(func(t *testing.T, mask uint16) {
		param := types.NewField(pos, pkg.Lookup("p"), ptr)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), types.NewSignature(nil, []*types.Field{param}, nil))
		p := ir.NewNameAt(pos, param.Sym, ptr)
		p.Class, p.Curfn = ir.PPARAM, fn
		param.Nname = p
		fn.Dcl = []*ir.Name{p}
		nilKey := ir.NewNilExpr(pos, ptr)
		as := ir.NewAssignStmt(pos, p, nilKey)
		conv := ir.NewConvExpr(pos, ir.OCONVNOP, raw, p)
		if mask&1 != 0 {
			conv.X = nilKey
		}
		if mask&2 != 0 {
			conv.SetInit(ir.Nodes{as})
		}
		if mask&4 != 0 {
			conv.TypeWord = p
		}
		if mask&8 != 0 {
			conv.SrcRType = p
		}
		if mask&16 != 0 {
			conv.ElemRType = p
		}
		if mask&32 != 0 {
			conv.ElemElemRType = p
		}
		if mask&64 != 0 {
			conv.SetType(ptr)
		}
		if mask&128 != 0 {
			conv.SetOp(ir.OCONV)
		}
		if mask&256 != 0 {
			conv.X = nil
		}
		if mask&512 != 0 {
			conv.X = ir.NewConvExpr(pos, ir.OCONVNOP, ptr, p)
		}
		if mask&1024 != 0 {
			p.Class = ir.PAUTO
		}
		if mask&2048 != 0 {
			p.SetAddrtaken(true)
		}
		if mask&4096 != 0 {
			p.SetIsClosureVar(true)
		}
		if mask&8192 != 0 {
			p.Curfn = nil
		}
		if mask&16384 != 0 {
			param.Nname = nil
		}
		if mask&32768 != 0 {
			fn.Body = ir.Nodes{as}
		}
		// Bits 1 through 9 invalidate the conversion or its operand.
		// Bits 10 through 15 affect the formal only, not a nil key.
		const sourceMask = 1<<10 - 1
		want := mask == 0 || mask&sourceMask == 1
		if got := ValidPointerMapKey(fn, conv); got != want {
			t.Fatalf("mask %016b: valid=%t, want %t", mask, got, want)
		}
	})
}
