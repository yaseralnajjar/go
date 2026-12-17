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

// Only the original allocation, passed in its original position to
// the checked target, may rely on the post-escape stack proof.
func FuzzCallTemp(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("calltemp.test", "calltemp")
	typ := types.Types[types.TINT]
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("F"), sig)
	other := ir.NewFunc(pos, pos, pkg.Lookup("G"), sig)
	for kind := range byte(3) {
		f.Add(kind, byte(0), byte(0))
		for bit := range 8 {
			f.Add(kind, byte(1<<bit), byte(3))
		}
	}
	f.Fuzz(func(t *testing.T, kind, change, index byte) {
		x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
		x.SetTypecheck(1)
		y := ir.NewNameAt(pos, pkg.Lookup("y"), typ)
		y.SetEsc(ir.EscNone)
		var arg, storage ir.Node
		switch kind % 3 {
		case 0:
			arg = ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(typ))
			storage = arg
		case 1:
			arg = ir.NewAddrExpr(pos, x)
			storage = x
		case 2:
			lit := ir.NewCompLitExpr(pos, ir.OARRAYLIT, types.NewArray(typ, 2), nil)
			lit.SetTypecheck(1)
			arg = ir.NewAddrExpr(pos, lit)
			storage = arg
		}
		storage.SetEsc(ir.EscNone)
		i := int(index % 8)
		args := make(ir.Nodes, 8)
		args[i] = arg
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, args)
		proof := ir.OwnershipCallTemp{Call: call, Target: fn, Index: i, Arg: arg, Storage: storage}
		if change&1 != 0 {
			storage.SetEsc(ir.EscHeap)
		}
		if change&2 != 0 {
			storage.SetEsc(ir.EscUnknown)
		}
		if change&4 != 0 {
			call.Fun = other.Nname
		}
		if change&8 != 0 {
			call.GoDefer = true
		}
		if change&16 != 0 {
			call.Args[i] = y
		}
		if change&32 != 0 {
			call.Args = call.Args[:i]
		}
		if change&64 != 0 {
			proof.Index = -1
		}
		if change&128 != 0 {
			if addr, ok := arg.(*ir.AddrExpr); ok {
				if addr.Op() == ir.OADDR {
					addr.X = y
				} else {
					addr.Prealloc = y
				}
			} else {
				proof.Storage = y
			}
		}
		if validCallTemp(proof) != (change == 0) {
			t.Fatalf("kind %d, change %#x, index %d", kind%3, change, i)
		}
	})
}
