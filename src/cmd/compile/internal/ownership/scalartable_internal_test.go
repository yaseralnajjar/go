// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Independently vary the three bounds, the callee's read-only parameter
// bits, and hidden operands that would invalidate the lifetime proof.
func FuzzScalarTableCall(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.scalartable", "scalartable")
	elem := types.Types[types.TUINT8]
	array := types.NewArray(elem, 16)
	typ := types.NewSlice(elem)
	params := []*types.Field{types.NewField(pos, nil, typ), types.NewField(pos, nil, typ)}
	target := ir.NewFunc(pos, pos, pkg.Lookup("Read"), types.NewSignature(nil, params, nil))
	for _, flags := range []uint16{0, 1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768} {
		f.Add(int8(0), int8(8), int8(16), flags)
	}
	f.Fuzz(func(t *testing.T, lo, hi, limit int8, flags uint16) {
		old, p := typecheck.Target, types.LocalPkg
		defer func() { typecheck.Target, types.LocalPkg = old, p }()
		typecheck.Target, types.LocalPkg = ir.NewPackage(true), pkg
		saveSummary(typecheck.Target, target, ir.OwnershipSummary{ReadOnly: []byte{^byte(flags) & 3}})
		x := ir.NewNameAt(pos, pkg.Lookup("table"), array)
		x.Class = ir.PEXTERN
		x.SetTypecheck(1)
		a := ir.NewAddrExpr(pos, x)
		a.SetType(types.NewPtr(array))
		x.SetAddrtaken(flags&4 == 0)
		s := ir.NewSliceExpr(pos, ir.OSLICE3ARR, a, ir.NewInt(pos, int64(lo)), ir.NewInt(pos, int64(hi)), ir.NewInt(pos, int64(limit)))
		s.SetType(typ)
		s.SetBounded(flags&8 == 0)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, ir.Nodes{s, s})
		call.NoInline = flags&16 == 0
		call.GoDefer = flags&32 != 0
		extra := ir.Nodes{ir.NewBlockStmt(pos, nil)}
		if flags&64 != 0 {
			s.SetInit(extra)
		}
		if flags&128 != 0 {
			a.SetInit(extra)
		}
		if flags&256 != 0 {
			a.Prealloc = x
		}
		if flags&512 != 0 {
			s.Low = ir.NewNameAt(pos, pkg.Lookup("i"), types.Types[types.TINT])
		}
		if flags&1024 != 0 {
			s.High = nil
		}
		if flags&2048 != 0 {
			s.SetOp(ir.OSLICEARR)
		}
		if flags&4096 != 0 {
			call.KeepAlive = []*ir.Name{x}
		}
		if flags&8192 != 0 {
			s.SetType(types.NewSlice(types.Types[types.TINT]))
		}
		if flags&16384 != 0 {
			call.Args = nil
		}
		if flags&32768 != 0 {
			call.SetInit(extra)
		}
		want := flags == 0 && lo >= 0 && lo <= hi && hi <= limit && limit <= 16
		if scalarTableUse(target, x, a, s, call, true) != want {
			t.Fatalf("slice [%d:%d:%d] flags %#x: want accepted = %v", lo, hi, limit, flags, want)
		}
	})
}
