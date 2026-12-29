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

// Compare the overlap check with a byte-by-byte model of four adjacent
// records. Include padding, a field in a second mask byte and views that
// straddle the receiver boundary.
func FuzzProjectedReceiver(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("audit.projected", "projected")
	pos := src.NoXPos
	var fields []*types.Field
	for i, k := range []types.Kind{types.TUINT8, types.TINT64, types.TINT16, types.TINT32, types.TINT16, types.TUINT8, types.TUINT8, types.TUINT8, types.TUINT8} {
		fields = append(fields, types.NewField(pos, pkg.Lookup(string(rune('A'+i))), types.Types[k]))
	}
	t := types.NewStruct(fields)
	array := types.NewArray(t, 4)
	types.CalcSize(array)
	width := t.Size()
	root := ir.NewNameAt(pos, pkg.Lookup("rows"), array)
	p := ir.NewNameAt(pos, pkg.Lookup("receiver"), types.NewPtr(t))
	f.Add(uint8(2), uint16(2), uint8(72), uint8(8), uint8(0))
	f.Add(uint8(0), uint16(1), uint8(3), uint8(1), uint8(0))
	f.Add(uint8(1), uint16(256), uint8(60), uint8(4), uint8(1))
	f.Fuzz(func(t *testing.T, index uint8, mask uint16, offset, size, flags uint8) {
		mask &= 511
		start := int64(index%4) * width
		a := loan{root: root, lo: start, hi: start + width, ranged: flags&1 != 0, viaRelay: flags&2 != 0}
		b := loan{root: root, lo: int64(offset) % array.Size()}
		b.hi = min(array.Size(), b.lo+int64(size))
		bits := []byte{byte(mask), byte(mask >> 8)}
		want := false
		for i := b.lo; i < b.hi; i++ {
			if i < start || i >= start+width {
				continue
			}
			if flags&3 != 0 || mask == 0 {
				want = true
				break
			}
			for j, field := range fields {
				if mask&(1<<j) != 0 && i-start >= field.Offset && i-start-field.Offset < field.Type.Size() {
					want = true
					break
				}
			}
		}
		if got := a.overlapsFields(b, p, bits); got != want {
			t.Fatalf("receiver %d mask %x range [%d,%d) flags %d: got %t, want %t", start, mask, b.lo, b.hi, flags, got, want)
		}
	})
}

// Derive the expected byte interval from the layout of a matrix. Both
// binding paths must preserve the dynamic index, including when a row
// has only one element and its byte interval is indistinguishable from
// that element's interval.
func FuzzStackRegion(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.matrix", "matrix")
	names := [...]*types.Sym{pkg.Lookup("p"), pkg.Lookup("q"), pkg.Lookup("r")}
	fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
	elem := types.Types[types.TUINT32]
	var roots [2]*ir.Name
	for i, width := range []int64{1, 5} {
		typ := types.NewArray(types.NewArray(elem, width), 3)
		types.CalcSize(typ)
		root := ir.NewNameAt(pos, pkg.Lookup(string(rune('a'+i))), typ)
		root.Class, root.Curfn = ir.PAUTO, fn
		roots[i] = root
	}
	column := ir.NewNameAt(pos, pkg.Lookup("i"), types.Types[types.TINT])
	column.Class, column.Curfn = ir.PAUTO, fn
	ptr := types.NewPtr(elem)
	f.Add(int64(1), int64(2), uint8(1))
	f.Add(int64(2), int64(-1), uint8(2))
	f.Add(int64(0), int64(0), uint8(3))
	f.Add(int64(1), int64(5), uint8(1))
	f.Fuzz(func(t *testing.T, i, j int64, mode uint8) {
		root := roots[mode&1]
		row := ir.NewIndexExpr(pos, root, ir.NewInt(pos, i))
		row.SetType(root.Type().Elem())
		row.SetTypecheck(1)
		cell := ir.NewIndexExpr(pos, row, ir.NewInt(pos, j))
		cell.SetType(elem)
		cell.SetTypecheck(1)
		dynamic := mode&2 != 0
		if dynamic {
			cell.Index = column
		}
		if mode&4 != 0 {
			cell.RType = column
		}
		p := ir.NewNameAt(pos, names[0], ptr)
		p.Class, p.Curfn = ir.PAUTO, fn
		addr := ir.NewAddrExpr(pos, cell)
		addr.SetType(p.Type())
		as := ir.NewAssignStmt(pos, p, addr)
		b, ok := localPointerSource(fn, as)
		src := joinedSource(addr)
		slot := joinedSlot(addr)
		width := row.Type().NumElem()
		if mode&4 != 0 || i < 0 || i >= 3 || !dynamic && (j < 0 || j >= width) {
			if ok || src.root != nil || slot.Root != nil {
				t.Fatal("accepted invalid projection")
			}
			return
		}
		first, length := i*width, width
		var index ir.Node
		if dynamic {
			index = column
		} else {
			first += j
			length = 1
		}
		want := ir.OwnershipSlotBorrow{Root: root, Lo: first * 4, Hi: (first + length) * 4, Index: index}
		if dynamic {
			want.Site = cell
			want.Stride = elem.Size()
		}
		if !ok || b.OwnershipSlotBorrow != want || slot != want || src.root != root || src.lo != want.Lo || src.hi != want.Hi || src.ranged != dynamic {
			t.Fatalf("invalid interval for matrix width %d, indices [%d][%d], mode %d", width, i, j, mode)
		}

		// Derive the same cell through a pointer to its row. This
		// introduces a nonzero base offset on all but the first row.
		base := ir.NewNameAt(pos, names[1], types.NewPtr(row.Type()))
		base.Class, base.Curfn = ir.PAUTO, fn
		rowAddr := ir.NewAddrExpr(pos, row)
		rowAddr.SetType(base.Type())
		bind := ir.NewAssignStmt(pos, base, rowAddr)
		base.Defn = bind
		parent, ok := localPointerSource(fn, bind)
		if !ok {
			t.Fatal("could not borrow a row")
		}
		deref := ir.NewStarExpr(pos, base)
		deref.SetType(row.Type())
		deref.SetTypecheck(1)
		via := ir.NewIndexExpr(pos, deref, cell.Index)
		via.SetType(elem)
		via.SetTypecheck(1)
		project := ir.NewAddrExpr(pos, via)
		project.SetType(ptr)
		link := ir.NewAssignStmt(pos, p, project)
		parents := map[*ir.Name]ir.OwnershipLocalBorrow{base: parent}
		throughRow := want
		if dynamic {
			throughRow.Site = via
		}
		got, ok := localPointerBinding(fn, link, parents)
		if !ok || got.Source != base || got.OwnershipSlotBorrow != throughRow {
			t.Fatal("projection through a row changed the cell interval")
		}
		via.RType = column
		if _, ok := localPointerBinding(fn, link, parents); ok {
			t.Fatal("accepted a projection with a hidden operand")
		}

		// Check each link separately. A copy preserves the region even
		// when the index no longer has its value at address selection.
		p.Defn = as
		borrows := map[*ir.Name]ir.OwnershipLocalBorrow{p: b}
		for _, name := range names[1:] {
			q := ir.NewNameAt(pos, name, ptr)
			q.Class, q.Curfn = ir.PAUTO, fn
			def := ir.NewAssignStmt(pos, q, p)
			q.Defn = def
			next, ok := localPointerBinding(fn, def, borrows)
			if !ok || next.Source != p || next.Def != def || next.OwnershipSlotBorrow != want {
				t.Fatalf("lost source or region copying %v into %v", p, q)
			}
			old := p.Defn
			p.Defn = nil
			if _, ok := localPointerBinding(fn, def, borrows); ok {
				t.Fatal("accepted a copy after removal of its source definition")
			}
			p.Defn = old
			borrows[q] = next
			p = q
		}
	})
}
