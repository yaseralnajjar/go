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

func TestRangeBytesProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("view.range", "view")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("scan"), types.NewSignature(nil, nil, nil))
	x := ir.NewNameAt(pos, pkg.Lookup("s"), types.Types[types.TSTRING])
	x.Class, x.Curfn = ir.PPARAM, fn
	buf := types.NewSlice(types.Types[types.TUINT8])
	conv := ir.NewConvExpr(pos, ir.OSTR2BYTES, buf, x)
	loop := ir.NewRangeStmt(pos, nil, nil, conv, nil, false)
	fn.Body = ir.Nodes{loop}
	views := []ir.OwnershipByteView{{Use: loop, Source: x, Conv: conv}}
	verify := func(label string, want bool) {
		t.Helper()
		if got := verifyByteViews(fn, views, nil) == nil; got != want {
			t.Fatalf("%s: got %v want %v", label, got, want)
		}
	}
	verify("original", true)
	conv.SetOp(ir.OSTR2BYTESTMP)
	verify("escape optimized", true)
	loop.RType = conv
	verify("hidden duplicate", false)
	loop.RType = nil
	conv.X = ir.NewString(pos, "different")
	verify("changed source", false)
	conv.X = x
	x.SetAddrtaken(true)
	verify("aliased source", false)
	x.SetAddrtaken(false)
	loop.X = ir.NewConvExpr(pos, ir.OSTR2BYTES, buf, x)
	verify("replacement", false)
}

// A synchronous reader may take the byte loan at any position. The
// read-only bit must belong to that position, even across bitmap words.
func TestLendBytesControls(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("view.controls", "controls")
	word := types.Types[types.TINT]
	buf := types.NewSlice(types.Types[types.TUINT8])
	for index := range 10 {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("caller"), types.NewSignature(nil, nil, nil))
		source := ir.NewNameAt(pos, pkg.Lookup("s"), types.Types[types.TSTRING])
		source.Class, source.Curfn = ir.PPARAM, fn
		conv := ir.NewConvExpr(pos, ir.OSTR2BYTES, buf, source)
		var args ir.Nodes
		var fields []*types.Field
		for i := range 10 {
			arg := indexInt(int64(i))
			if i == index {
				arg = conv
			}
			args = append(args, arg)
			fields = append(fields, types.NewField(pos, pkg.Lookup("p"), arg.Type()))
		}
		target := ir.NewFunc(pos, pos, pkg.Lookup("send"), types.NewSignature(nil, fields, nil))
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, args)
		fn.Body = ir.Nodes{call}
		v := ir.OwnershipByteView{Use: call, Target: target, Conv: conv, Source: source, Index: index}
		fact := ir.OwnershipSummary{ReadOnly: make([]byte, 2), ElementsOnly: true}
		fact.ReadOnly[index/8] = 1 << uint(index%8)
		check := func(label string, want bool) {
			t.Helper()
			if got := validByteView(fn, v, fact); got != want {
				t.Fatalf("parameter %d: %s: got %t want %t", index, label, got, want)
			}
		}
		check("original", true)
		other := (index + 1) % len(args)
		v.Index = other
		check("stale position", false)
		v.Index = index
		array := ir.NewNameAt(pos, pkg.Lookup("a"), types.NewArray(word, 2))
		array.Class, array.Curfn = ir.PAUTO, fn
		read := ir.NewIndexExpr(pos, array, indexInt(1))
		read.SetType(word)
		call.Args[other] = read
		check("array", true)
		read.RType = indexInt(0)
		check("hidden operand", false)
		read.RType = nil
		read.Index = indexInt(2)
		check("out of bounds", false)
		read.Index = indexInt(0)
		clear(fact.ReadOnly)
		fact.ReadOnly[other/8] = 1 << uint(other%8)
		check("wrong effect", false)
	}
}
