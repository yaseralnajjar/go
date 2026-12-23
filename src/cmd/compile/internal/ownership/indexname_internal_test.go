// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"math"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Keep the bounds proof separate from the offset proof. Even a known
// nonnegative index can exceed the length of this particular slice.
func FuzzIndexNames(f *testing.F) {
	initReleaseTestTypes()
	for _, i := range []int64{-1, 0, 1, 2, math.MaxInt64} {
		for mask := range uint8(32) {
			f.Add(i, mask)
		}
	}
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.offset", "offset")
	word := types.Types[types.TINT]
	slice := types.NewSlice(word)
	void := types.NewSignature(nil, nil, nil)
	f.Fuzz(func(t *testing.T, i int64, mask uint8) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("work"), void)
		x := ir.NewNameAt(pos, pkg.Lookup("i"), word)
		x.Class, x.Curfn = ir.PAUTO, fn
		x.SetAddrtaken(mask&1 != 0)
		as := ir.NewAssignStmt(pos, x, ir.NewBasicLit(pos, word, constant.MakeInt64(i)))
		as.Def, x.Defn = true, as
		s := ir.NewNameAt(pos, pkg.Lookup("s"), slice)
		s.Class, s.Curfn = ir.PAUTO, fn
		idx := ir.NewIndexExpr(pos, s, x)
		idx.SetType(word)
		store := ir.NewAssignStmt(pos, idx, ir.NewInt(pos, 4))
		other := ir.NewNameAt(pos, pkg.Lookup("j"), word)
		other.Class, other.Curfn = ir.PAUTO, fn
		dst := other
		if mask&2 != 0 {
			dst = x
		}
		write := ir.NewAssignStmt(pos, dst, ir.NewInt(pos, 2))
		var change ir.Node = write
		if mask&4 != 0 {
			change = ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{write}, nil)
		}
		if mask&8 != 0 {
			change = ir.NewForStmt(pos, nil, nil, nil, ir.Nodes{change}, false)
		}
		var def ir.Node = as
		if mask&32 != 0 {
			tuple := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{other, x}, ir.Nodes{ir.NewBasicLit(pos, word, constant.MakeInt64(1)), as.Y})
			tuple.Def, x.Defn, other.Defn = true, tuple, tuple
			def = tuple
		}
		fn.Body = ir.Nodes{def, change, store}
		if mask&16 != 0 {
			fn.Body[1], fn.Body[2] = fn.Body[2], fn.Body[1]
		}
		if mask&64 != 0 {
			key := ir.NewNameAt(pos, pkg.Lookup("key"), word)
			key.Class, key.Curfn = ir.PAUTO, fn
			copy := ir.NewAssignStmt(pos, key, x)
			copy.Def, key.Defn = true, copy
			fn.Body = append(ir.Nodes{def, copy}, fn.Body[1:]...)
			idx.Index = key
		}
		before := idx.Index
		resolveIndexNames(fn, nil)
		want := i >= 0 && mask&3 == 0
		if idx.Bounded() || want && bound(idx.Index, -1) != i || !want && idx.Index != before {
			t.Fatalf("index %d, changes %08b, op %v bounded %t", i, mask, idx.Index.Op(), idx.Bounded())
		}
	})
}

// An immutable local can carry the result of a mask without duplicating
// its computation. Reassignment or an escaping address cancels the fact.
func FuzzMaskedIndexNames(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.masked", "masked")
	word := types.Types[types.TINT]
	void := types.NewSignature(nil, nil, nil)
	for _, mask := range []int64{-1, 0, 1, 254, 255, 256, math.MaxInt64} {
		f.Add(mask, uint8(1), uint8(128), uint8(0))
	}
	f.Fuzz(func(t *testing.T, mask int64, shift, n, change uint8) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("masked"), void)
		local := func(name string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			return x
		}
		array := local("a", types.NewArray(word, int64(n)))
		arg := local("x", word)
		idx := local("i", word)
		and := ir.NewBinaryExpr(pos, ir.OAND, arg, ir.NewInt(pos, mask))
		and.SetType(word)
		shr := ir.NewBinaryExpr(pos, ir.ORSH, and, ir.NewInt(pos, int64(shift)))
		shr.SetType(word)
		def := ir.NewAssignStmt(pos, idx, shr)
		def.Def, idx.Defn = true, def
		fn.Body = ir.Nodes{def}
		if change&1 != 0 {
			idx.SetAddrtaken(true)
		}
		if change&2 != 0 {
			fn.Body.Append(ir.NewAssignStmt(pos, idx, ir.NewInt(pos, 256)))
		}
		access := ir.NewIndexExpr(pos, array, idx)
		access.SetType(word)
		fn.Body.Append(ir.NewAssignStmt(pos, access, ir.NewInt(pos, 1)))
		resolveIndexNames(fn, nil)
		want := change&3 == 0 && mask >= 0 && mask>>shift < int64(n)
		if access.Bounded() != want || access.Index != idx {
			t.Fatalf("mask %d, shift %d, length %d, changes %d, bounded %t", mask, shift, n, change, access.Bounded())
		}
	})
}
