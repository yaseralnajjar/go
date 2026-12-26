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

func TestArrayViewIdentity(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("array.view", "view")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("borrow"), types.NewSignature(nil, nil, nil))
	elem := types.Types[types.TUINT8]
	for _, change := range []string{"base", "lower", "upper", "capacity", "heap", "address", "definition"} {
		t.Run(change, func(t *testing.T) {
			root := ir.NewNameAt(pos, pkg.Lookup("a"), types.NewArray(elem, 8))
			root.Class, root.Curfn = ir.PAUTO, fn
			p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewSlice(elem))
			p.Class, p.Curfn = ir.PAUTO, fn
			addr := ir.NewAddrExpr(pos, root)
			v := ir.NewSliceExpr(pos, ir.OSLICE3ARR, addr, ir.NewInt(pos, 1), ir.NewInt(pos, 3), ir.NewInt(pos, 4))
			def := ir.NewAssignStmt(pos, p, v)
			def.Def, p.Defn = true, def
			c := checker{reborrows: map[*ir.Name]loan{p: {root: root}}}
			c.recordStackViews()
			b := c.localBorrows[p]
			if !validArrayView(fn, p, b) {
				t.Fatal("rejected original view")
			}
			switch change {
			case "base":
				addr.X = ir.NewNameAt(pos, pkg.Lookup("b"), root.Type())
			case "lower":
				v.Low = ir.NewInt(pos, 0)
			case "upper":
				v.High = ir.NewInt(pos, 4)
			case "capacity":
				v.Max = ir.NewInt(pos, 5)
			case "heap":
				root.SetEsc(ir.EscHeap)
			case "address":
				p.SetAddrtaken(true)
			case "definition":
				p.Defn = ir.Copy(def)
			}
			if validArrayView(fn, p, b) {
				t.Fatal("accepted changed view")
			}
		})
	}
}

// The recorded interval must survive mutation of the IR. In particular,
// changing only the inner index keeps the same root and element type.
func TestLocalPointerSource(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("local.source", "source")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), types.NewSignature(nil, nil, nil))
	elem := types.Types[types.TUINT16]
	row := types.NewArray(elem, 4)
	matrix := types.NewArray(row, 3)
	types.CalcSize(matrix)
	root := ir.NewNameAt(pos, pkg.Lookup("a"), matrix)
	root.Class, root.Curfn = ir.PAUTO, fn
	p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewPtr(elem))
	p.Class, p.Curfn = ir.PAUTO, fn
	outer := ir.NewIndexExpr(pos, root, ir.NewInt(pos, 1))
	outer.SetType(row)
	outer.SetTypecheck(1)
	inner := ir.NewIndexExpr(pos, outer, ir.NewInt(pos, 2))
	inner.SetType(elem)
	inner.SetTypecheck(1)
	addr := ir.NewAddrExpr(pos, inner)
	addr.SetType(p.Type())
	def := ir.NewAssignStmt(pos, p, addr)
	def.Def, p.Defn = true, def
	b, ok := localPointerSource(fn, def)
	if !ok || b.Root != root || b.Lo != 12 || b.Hi != 14 {
		t.Fatalf("bad range [%d,%d)", b.Lo, b.Hi)
	}
	addr.Prealloc = p
	if joinedSource(addr).root != nil {
		t.Fatal("accepted a preallocated address as an ordinary borrow")
	}
	addr.Prealloc = nil
	inner.Index = ir.NewInt(pos, 3)
	c, ok := localPointerSource(fn, def)
	if !ok || c.Lo != 14 || c.Hi != 16 || c.Lo != b.Hi {
		t.Fatal("failed to distinguish adjacent elements")
	}
	index := ir.NewNameAt(pos, pkg.Lookup("i"), types.Types[types.TINT])
	index.Class, index.Curfn = ir.PAUTO, fn
	inner.Index = index
	d, ok := localPointerSource(fn, def)
	if !ok || d.Root != root || d.Lo != 8 || d.Hi != 16 || d.Index != index {
		t.Fatal("variable index must borrow the complete inner array")
	}
	conv := ir.NewConvExpr(pos, ir.OCONVNOP, p.Type(), addr)
	def.Y = conv
	if projected, ok := localPointerSource(fn, def); !ok || projected.OwnershipSlotBorrow != d.OwnershipSlotBorrow {
		t.Fatal("conversion changed the selected array cell")
	}
	conv.TypeWord = index
	if _, ok := localPointerSource(fn, def); ok {
		t.Fatal("accepted a conversion with a hidden type operand")
	}
	conv.TypeWord = nil
	conv.SetCheckPtr(true)
	if _, ok := localPointerSource(fn, def); ok {
		t.Fatal("accepted a conversion with a pointer check")
	}
	conv.SetCheckPtr(false)
	conv.SetType(types.NewPtr(types.Types[types.TINT16]))
	if _, ok := localPointerSource(fn, def); ok {
		t.Fatal("accepted a conversion that changes the pointee")
	}
	def.Y = addr
	frozen := joinedSlot(addr)
	if frozen != d.OwnershipSlotBorrow || joinedSource(addr) != stackLoan(frozen) {
		t.Fatal("inconsistent selection and local borrow regions")
	}
	other := ir.NewNameAt(pos, pkg.Lookup("j"), index.Type())
	other.Class, other.Curfn = ir.PAUTO, fn
	inner.Index = other
	if joinedSlot(addr) == frozen || joinedSource(addr) != stackLoan(frozen) {
		t.Fatal("changing an index must change its identity but not its overlap interval")
	}
	inner.Index = index
	index.SetAddrtaken(true)
	if joinedSource(addr).root != nil {
		t.Fatal("selected through an address-taken index")
	}
	if _, ok := localPointerSource(fn, def); ok {
		t.Fatal("accepted an address-taken index")
	}
	index.SetAddrtaken(false)
	outer.Index = index
	if _, ok := localPointerSource(fn, def); ok {
		t.Fatal("accepted a second variable projection")
	}
	outer.Index = ir.NewInt(pos, 1)
	inner.RType = index
	if _, ok := localPointerSource(fn, def); ok {
		t.Fatal("accepted a hidden type operand")
	}
	inner.RType = nil
	for _, i := range []int64{-1, 4, 1 << 62} {
		inner.Index = ir.NewInt(pos, i)
		if _, ok := localPointerSource(fn, def); ok {
			t.Errorf("accepted index %d", i)
		}
	}
}
