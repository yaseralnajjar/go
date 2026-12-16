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

// A borrowed string remains immutable even when escape analysis can
// eliminate the copy independently. Recheck both forms at the final use.
func FuzzLendBytes(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("view.bytes", "bytes")
	str := types.Types[types.TSTRING]
	buf := types.NewSlice(types.Types[types.TUINT8])
	field := types.NewField(pos, pkg.Lookup("p"), buf)
	sig := types.NewSignature(nil, []*types.Field{field}, nil)
	target := ir.NewFunc(pos, pos, pkg.Lookup("read"), sig)
	other := ir.NewFunc(pos, pos, pkg.Lookup("other"), sig)
	for bit := range 20 {
		f.Add(uint32(1)<<bit, true)
	}
	f.Add(uint32(0), true)
	f.Add(uint32(0), false)
	f.Fuzz(func(t *testing.T, change uint32, optimized bool) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("caller"), types.NewSignature(nil, nil, nil))
		x := ir.NewNameAt(pos, pkg.Lookup("s"), str)
		x.Class, x.Curfn = ir.PPARAM, fn
		conv := ir.NewConvExpr(pos, ir.OSTR2BYTES, buf, x)
		if optimized {
			conv.SetOp(ir.OSTR2BYTESTMP)
		}
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, ir.Nodes{conv})
		fn.Body = ir.Nodes{call}
		v := ir.OwnershipByteView{Use: call, Target: target, Conv: conv, Source: x}
		fact := ir.OwnershipSummary{ReadOnly: []byte{1}, ElementsOnly: true}
		if change&1 != 0 {
			fact.ReadOnly = nil
		}
		if change&2 != 0 {
			fact.ElementsOnly = false
		}
		if change&4 != 0 {
			fact.Unwinds = true
		}
		if change&8 != 0 {
			fact.MinLength = 1
		}
		if change&16 != 0 {
			call.GoDefer = true
		}
		if change&32 != 0 {
			call.IsDDD = true
		}
		if change&64 != 0 {
			x.SetAddrtaken(true)
		}
		if change&128 != 0 {
			x.Curfn = nil
		}
		if change&256 != 0 {
			conv.X = ir.NewString(pos, "other")
		}
		if change&512 != 0 {
			call.Fun = other.Nname
		}
		if change&1024 != 0 {
			call.Args = append(call.Args, x)
		}
		if change&2048 != 0 {
			fn.Body = append(fn.Body, call)
		}
		if change&4096 != 0 {
			v.Index = 1
		}
		if change&8192 != 0 {
			v.Low = ir.NewInt(pos, 0)
		}
		if change&16384 != 0 {
			v.Source = nil
		}
		if change&32768 != 0 {
			conv.SetInit(ir.Nodes{ir.NewReturnStmt(pos, nil)})
		}
		if change&(1<<16) != 0 {
			conv.MarkNonNil()
		}
		if change&(1<<17) != 0 {
			conv.ElemRType = x
		}
		if change&(1<<18) != 0 {
			call.RType = x
		}
		if change&(1<<19) != 0 {
			second := ir.NewCallExpr(pos, ir.OCALLFUNC, other.Nname, nil)
			second.RType = conv
			fn.Body = append(fn.Body, second)
		}
		rejected := verifyByteViews(fn, []ir.OwnershipByteView{v}, map[*ir.Func]ir.OwnershipSummary{target: fact}) != nil
		if rejected != (change != 0) {
			t.Fatalf("change %#x optimized %t: rejected %t", change, optimized, rejected)
		}
	})
}
