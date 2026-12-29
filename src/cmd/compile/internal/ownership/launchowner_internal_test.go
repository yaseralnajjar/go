// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Compare argument classification with a set of reads and outgoing
// names, without walking the IR. This precedes the move check: multiple
// occurrences must each reach it so the second send cannot reuse a slot.
func FuzzLaunchArguments(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.launchargs", "launchargs")
	main := ir.NewFunc(pos, pos, pkg.Lookup("main"), types.NewSignature(nil, nil, nil))
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	ch := types.NewChan(word, types.Cboth)
	var owners [4]*ir.Name
	for i := range owners {
		p := ir.NewNameAt(pos, pkg.LookupNum("p", i), ptr)
		p.Class, p.Curfn = ir.PAUTO, main
		owners[i] = p
	}
	for _, input := range [][]byte{{}, {0}, {4, 0}, {0, 1, 4, 5}, {4, 6, 2, 0, 8}, {1, 1}, {3, 5}, {8, 9, 10}, {11, 0}, {0, 12}, {0, 13}, {0, 14}, {0, 15}} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 24 {
			return
		}
		var args ir.Nodes
		var fields []*types.Field
		var want []int
		var sends, reads uint8
		bad := false
		for i, b := range input {
			root := b & 3
			var v ir.Node
			switch b & 15 {
			case 0, 1, 2, 3:
				v = owners[root]
				sends |= 1 << root
				want = append(want, i)
			case 4, 5, 6, 7, 11:
				load := ir.NewStarExpr(pos, owners[root])
				load.SetType(word)
				load.SetTypecheck(1)
				if b&15 == 11 {
					load.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
					bad = true
				}
				reads |= 1 << root
				v = load
			case 8:
				v = ir.NewInt(pos, int64(b))
				v.SetType(word)
			case 9:
				h := ir.NewNameAt(pos, pkg.LookupNum("ch", i), ch)
				h.Class, h.Curfn = ir.PAUTO, main
				v = h
			case 10:
				n := ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(word))
				n.SetType(ptr)
				n.SetTypecheck(1)
				v = n
				want = append(want, i)
			default:
				x := ir.NewNameAt(pos, pkg.LookupNum("other", i), ptr)
				x.Class, x.Curfn = ir.PAUTO, main
				switch b & 3 {
				case 0:
					x.SetAddrtaken(true)
				case 1:
					x.Curfn = nil
				case 2:
					x.Class = ir.PPARAM
				case 3:
					x.SetIsClosureVar(true)
				}
				bad = true
				v = x
			}
			args = append(args, v)
			fields = append(fields, types.NewField(pos, pkg.LookupNum("arg", i), v.Type()))
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("worker"), types.NewSignature(nil, fields, nil))
		for _, field := range fields {
			p := ir.NewNameAt(pos, field.Sym, field.Type)
			p.Class, p.Curfn = ir.PPARAM, fn
			fn.Dcl = append(fn.Dcl, p)
			field.Nname = p
		}
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, args)
		if bad || reads&^sends != 0 {
			want = nil
		}
		if got := launchOwnerParams(main, fn, call); !slices.Equal(got, want) {
			t.Fatalf("arguments %x: positions %v, want %v", input, got, want)
		}
	})
}

// Compare launch reads with a fresh slice of the declared dimensions.
// A hidden initializer, an unowned header or a read in spare capacity
// must prevent staging, even when the argument is converted to int.
func FuzzLaunchSliceRead(f *testing.F) {
	const (
		makeInit uint8 = 1 << iota
		notDefinition
		noDefinition
		indexInit
		readInit
		convert
		conversionInit
		notOwned
	)
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.launchslice", "launchslice")
	elem := types.Types[types.TUINT8]
	typ := types.NewSlice(elem)
	for _, flags := range []uint8{0, 1, 2, 4, 8, 16, 32, 64, 128} {
		for _, i := range []int64{-1, 0, 2, 3, 4, 1<<63 - 1} {
			f.Add(uint8(3), uint8(4), i, flags)
		}
	}
	f.Fuzz(func(t *testing.T, length, capacity uint8, index int64, flags uint8) {
		x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
		x.Class = ir.PAUTO
		m := ir.NewMakeExpr(pos, ir.OMAKESLICE, ir.NewInt(pos, int64(length)), ir.NewInt(pos, int64(capacity)))
		m.SetType(typ)
		def := ir.NewAssignStmt(pos, x, m)
		def.Def = true
		x.Defn = def
		init := ir.Nodes{ir.NewBlockStmt(pos, nil)}
		if flags&makeInit != 0 {
			m.SetInit(init)
		}
		if flags&notDefinition != 0 {
			def.Def = false
		}
		if flags&noDefinition != 0 {
			x.Defn = nil
		}
		i := ir.NewInt(pos, index)
		if flags&indexInit != 0 {
			i.(*ir.BasicLit).SetInit(init)
		}
		n := ir.NewIndexExpr(pos, x, i)
		n.SetType(elem)
		if flags&readInit != 0 {
			n.SetInit(init)
		}
		var v ir.Node = n
		if flags&convert != 0 {
			conv := ir.NewConvExpr(pos, ir.OCONV, types.Types[types.TINT], n)
			if flags&conversionInit != 0 {
				conv.SetInit(init)
			}
			v = conv
		}
		owners := map[*ir.Name]bool{x: flags&notOwned == 0}
		want := flags&(makeInit|notDefinition|noDefinition|indexInit|readInit|notOwned) == 0 &&
			(flags&convert == 0 || flags&conversionInit == 0) && length <= capacity && index >= 0 && index < int64(length)
		if got := launchRead(v, owners); got != want {
			t.Fatalf("length %d capacity %d index %d flags %#x: got %t, want %t", length, capacity, index, flags, got, want)
		}
	})
}
