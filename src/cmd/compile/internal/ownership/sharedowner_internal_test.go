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

// Compare a chain of reborrows with direct indexing of the same table.
// A pointer observation anywhere in the chain must prevent replacement.
func FuzzCellBindings(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.cells", "cells")
	word := types.Types[types.TINT]
	array := types.NewArray(types.NewArray(word, 3), 2)
	sig := types.NewSignature(nil, nil, nil)
	for i := range 32 {
		f.Add(int8(1), int8(2), byte(i))
	}
	f.Add(int8(-1), int8(0), byte(0))
	f.Add(int8(1), int8(3), byte(0))
	f.Fuzz(func(t *testing.T, row, col int8, mode byte) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), sig)
		local := func(name string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			return x
		}
		slot := ir.NewNameAt(pos, pkg.Lookup("table"), array)
		slot.Class = ir.PEXTERN
		p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewPtr(array))
		p.Class = ir.PEXTERN
		root := &cellOwner{root: p}
		bindings := cellBindings{p: {owner: root}}
		load := func(x *ir.Name) *ir.StarExpr {
			v := ir.NewStarExpr(pos, x)
			v.SetType(x.Type().Elem())
			v.SetTypecheck(1)
			return v
		}
		indices := []int8{row, col}
		names := []*ir.Name{p}
		for depth, index := range indices {
			base := names[len(names)-1]
			if depth != 0 && mode&16 != 0 {
				child := ir.NewFunc(pos, pos, pkg.Lookup("child"), sig)
				child.ClosureParent = fn
				fn = child
				base = ir.NewClosureVar(pos, fn, base)
			}
			v := load(base)
			var subscript ir.Node = ir.NewInt(pos, int64(index))
			dynamic := mode&(1<<depth) != 0
			if dynamic {
				subscript = local("i", word)
			}
			at := ir.NewIndexExpr(pos, v, subscript)
			at.SetType(v.Type().Elem())
			at.SetTypecheck(1)
			addr := ir.NewAddrExpr(pos, at)
			b := bindings.source(addr, nil)
			valid := !dynamic && index >= 0 && int64(index) < v.Type().NumElem()
			if !valid {
				if b.owner != nil {
					t.Fatal("accepted a variable or out-of-bounds index")
				}
				return
			}
			if b.owner != root {
				t.Fatal("lost the original owner")
			}
			q := local("q", addr.Type())
			bindings[q] = b
			names = append(names, q)
			if mode&4 != 0 {
				r := local("r", q.Type())
				bindings[r] = bindings.source(q, nil)
				names = append(names, r)
			}
		}
		ret := ir.NewReturnStmt(pos, []ir.Node{load(names[len(names)-1])})
		fn.Body = ir.Nodes{ret}
		check := cellInspector{bindings: bindings, fn: fn}
		check.visit(fn)
		if root.invalid || root.changed {
			t.Fatal("reading a value exposed its address or marked it mutable")
		}
		dst := load(names[int(mode>>4)%len(names)])
		check.visit(ir.NewAssignStmt(pos, dst, dst))
		if !root.changed {
			t.Fatal("write through a projected alias did not reach the owner")
		}
		if mode&8 != 0 {
			check.visit(names[int(mode>>4)%len(names)])
			if !root.invalid {
				t.Fatal("pointer use did not invalidate the owner")
			}
			return
		}
		root.storage = slot
		bindings.rewrite(fn)
		x := ret.Results[0]
		for depth := len(indices) - 1; depth >= 0; depth-- {
			at, ok := x.(*ir.IndexExpr)
			if !ok || ir.Int64Val(at.Index) != int64(indices[depth]) {
				t.Fatalf("wrong index at depth %d", depth)
			}
			x = at.X
		}
		if x != slot {
			t.Fatal("wrong backing storage")
		}
	})
}

// A bound must hold for both possible selections, independently of
// a stale bounded bit, and of any writes after the address was taken.
func FuzzCellSelection(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.selectors", "selectors")
	word := types.Types[types.TINT]
	array := types.NewArray(word, 3)
	types.CalcSize(array)
	sig := types.NewSignature(nil, nil, nil)
	for a := int8(-1); a <= 3; a++ {
		for b := int8(-1); b <= 3; b++ {
			f.Add(a, b, int8(-1), true)
		}
	}
	f.Fuzz(func(t *testing.T, left, right, later int8, marked bool) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("take"), sig)
		local := func(name string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Curfn, x.Class = fn, ir.PAUTO
			return x
		}
		i := local("i", word)
		branch := local("branch", types.Types[types.TBOOL])
		p := local("p", types.NewPtr(array))
		q := local("q", types.NewPtr(word))
		x := ir.NewStarExpr(pos, p)
		x.SetType(array)
		x.SetTypecheck(1)
		at := ir.NewIndexExpr(pos, x, i)
		at.SetType(word)
		at.SetTypecheck(1)
		at.SetBounded(marked)
		addr := ir.NewAddrExpr(pos, at)
		def := ir.NewAssignStmt(pos, q, addr)
		def.Def, q.Defn = true, def
		set := func(n int8) ir.Node { return ir.NewAssignStmt(pos, i, indexInt(int64(n))) }
		fn.Body = ir.Nodes{ir.NewIfStmt(pos, branch, ir.Nodes{set(left)}, ir.Nodes{set(right)}), def, set(later)}
		root := &cellOwner{root: p}
		names := cellBindings{p: {owner: root}}
		indices := proveCellIndices(fn, nil, arraySelection)
		b := names.source(addr, func(at *ir.IndexExpr) (indexInterval, bool) {
			r, ok := indices[at]
			return r, ok
		})
		want := left >= 0 && left < 3 && right >= 0 && right < 3
		if (b.owner == root) != want || at.Bounded() != marked {
			t.Fatalf("branches %d and %d, later %d, marked %t: got owner %t, want %t", left, right, later, marked, b.owner == root, want)
		}

		// The same selector into the middle of a larger allocation
		// must use the visible length, even for a stale bounded index.
		buf := local("buf", types.NewSlice(word))
		sub := ir.NewSliceExpr(pos, ir.OSLICE, buf, ir.NewInt(pos, 5), ir.NewInt(pos, 8), nil)
		sub.SetType(buf.Type())
		sub.SetTypecheck(1)
		at.X = sub
		storage := &cellOwner{root: buf, dimensions: extent{2, 12}}
		names[buf] = cellBinding{owner: storage}
		selected := proveCellIndices(fn, nil, names.selection)
		window := names.source(addr, func(idx *ir.IndexExpr) (indexInterval, bool) {
			r, ok := selected[idx]
			return r, ok
		})
		if (window.owner == storage) != want || want && (window.bounds().start.max != 5 || storage.elements != 8 || selected[at] != indices[at]) {
			t.Fatalf("window selection %d or %d: got %+v, want valid %t", left, right, window, want)
		}
		// Replace the address with the snapshot assignment as lowering
		// does. A stale proof must not survive a change to the body.
		key := local("saved", word)
		save := ir.NewAssignStmt(pos, key, i)
		save.Def, key.Defn = true, save
		fn.Body[1] = save
		target := ir.NewPackage(true)
		lo, hi := uint64(min(left, right)), uint64(max(left, right))
		if want && indices[at] != (indexInterval{lo, hi, hi - lo}) {
			t.Fatalf("selection %d or %d produced %+v", left, right, indices[at])
		}
		target.OwnershipCellIndices = map[*ir.Name]ir.OwnershipCellIndex{
			key: {Origin: key, Length: 3, Lo: lo, Hi: hi, Step: hi - lo},
		}
		target.OwnershipCellOrigins = map[*ir.Func][]*ir.Name{fn: {key}}
		if got := verifyCellIndices(target, fn); got != want {
			t.Fatalf("snapshot after %d and %d, later %d: got %t, want %t", left, right, later, got, want)
		}
		if !want {
			return
		}
		// Even a subscript that stays in bounds may alias a different
		// guard if lowering changes its stride.
		record := target.OwnershipCellIndices[key]
		record.Step++
		target.OwnershipCellIndices[key] = record
		if verifyCellIndices(target, fn) {
			t.Fatal("accepted narrower guard region")
		}
		record.Step--
		target.OwnershipCellIndices[key] = record
		fn.Body[2] = ir.NewAssignStmt(pos, key, indexInt(0))
		if verifyCellIndices(target, fn) {
			t.Fatal("accepted reassigned snapshot")
		}
		fn.Body[2] = set(later)
		fn.Body[0].(*ir.IfStmt).Else[0] = set((right + 1) % 3)
		if verifyCellIndices(target, fn) {
			t.Fatal("accepted changed in-bounds selection")
		}
		fn.Body[0].(*ir.IfStmt).Else[0] = set(3)
		if verifyCellIndices(target, fn) {
			t.Fatal("accepted stale bounds")
		}
		fn.Body[0].(*ir.IfStmt).Else[0] = set(right)
		fn.Body[1] = def
		if verifyCellIndices(target, fn) {
			t.Fatal("accepted missing snapshot")
		}
	})
}

// Compare the promoted array and scalar header reads against a real Go
// slice. The subscript is itself a read through another alias. Losing the
// inner visit could leave the old header live after its declaration is gone.
func FuzzCellSlices(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.buffers", "buffers")
	word := types.Types[types.TINT]
	slice := types.NewSlice(word)
	sig := types.NewSignature(nil, nil, nil)
	for mode := range byte(8) {
		f.Add(byte(3), byte(7), mode)
	}
	f.Fuzz(func(t *testing.T, size, spare, mode byte) {
		n := int(size) + 1
		buf := make([]int, n, n+int(spare))
		fn := ir.NewFunc(pos, pos, pkg.Lookup("use"), sig)
		local := func(name string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			return x
		}
		x, y := local("x", slice), local("y", slice)
		m := ir.NewMakeExpr(pos, ir.OMAKESLICE, ir.NewInt(pos, int64(len(buf))), ir.NewInt(pos, int64(cap(buf))))
		m.SetType(slice)
		b := localCell(fn, x, m)
		if b == nil {
			t.Fatal("lost fixed backing array")
		}
		bindings := cellBindings{x: {owner: b}}
		bindings[y] = bindings.source(x, nil)
		if mode&4 != 0 {
			x, y = y, x
		}
		at := func(base, index ir.Node) *ir.IndexExpr {
			v := ir.NewIndexExpr(pos, base, index)
			v.SetType(word)
			v.SetTypecheck(1)
			return v
		}
		query := func(op ir.Op, x ir.Node) ir.Node {
			v := ir.NewUnaryExpr(pos, op, x)
			v.SetType(word)
			return v
		}
		i := ir.NewInt(pos, int64(mode)%int64(n))
		dst := at(x, at(y, i))
		store := ir.NewAssignStmt(pos, dst, query(ir.OLEN, y))
		ret := ir.NewReturnStmt(pos, []ir.Node{query(ir.OCAP, x)})
		fn.Body = ir.Nodes{store, ret}
		check := cellInspector{bindings: bindings, fn: fn}
		check.visit(fn)
		if b.invalid || !b.changed {
			t.Fatal("lost a store through a stable header")
		}
		switch mode & 3 {
		case 1:
			check.visit(ir.NewAddrExpr(pos, dst))
		case 2:
			check.visit(ir.NewAssignStmt(pos, y, x))
		case 3:
			check.visit(ir.NewSliceExpr(pos, ir.OSLICE, x, nil, nil, nil))
		}
		if mode&3 != 0 {
			if !b.invalid {
				t.Fatal("missed an escaping or changing alias")
			}
			return
		}
		b.storage = local("array", types.NewArray(word, b.dimensions.length))
		bindings.rewrite(fn)
		outer := store.X.(*ir.IndexExpr)
		inner := outer.Index.(*ir.IndexExpr)
		if inner.X != b.storage || outer.X != b.storage || inner.Index != i {
			t.Fatal("nested index changed identity or position")
		}
		if b.storage.Type().NumElem() != int64(len(buf)) || ir.Int64Val(store.Y) != int64(len(buf)) || ir.Int64Val(ret.Results[0]) != int64(cap(buf)) {
			t.Fatal("rewritten bounds or header disagree with Go")
		}
	})
}

// FuzzCellWindows uses Go's own two- and three-index slicing as the
// oracle. Check capacity as well as length, including empty views which
// may expose more of the original array through a subsequent slice.
func FuzzCellWindows(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{0, 2, 10, 12, 2, 1, 4, 5, 1, 2, 0, 0})
	f.Add([]byte{2, 2, 2, 4, 0, 0, 2, 0})
	f.Add([]byte{2, 2, 6, 8, 0, 0, 7, 0})
	f.Add([]byte{0, 255, 1, 0})
	f.Fuzz(func(t *testing.T, steps []byte) {
		var a [12]int
		buf := a[:4]
		w := cellWindow{length: fixedSize(int64(len(buf))), capacity: fixedSize(int64(cap(buf)))}
		for len(steps) >= 4 {
			mode := steps[0] % 4
			lo, hi, limit := int(int8(steps[1])), int(int8(steps[2])), int(int8(steps[3]))
			steps = steps[4:]
			op := ir.OSLICE
			var low, high, max ir.Node
			low = ir.NewInt(src.NoXPos, int64(lo))
			high = ir.NewInt(src.NoXPos, int64(hi))
			switch mode {
			case 1:
				high = nil
			case 2:
				op = ir.OSLICE3
				max = ir.NewInt(src.NoXPos, int64(limit))
			case 3:
				low = nil
			}
			s := ir.NewSliceExpr(src.NoXPos, op, nil, low, high, max)
			next, ok := w.sub(s, nil, nil)
			valid := func() (valid bool) {
				defer func() { recover() }()
				switch mode {
				case 0:
					buf = buf[lo:hi]
				case 1:
					buf = buf[lo:]
				case 2:
					buf = buf[lo:hi:limit]
				case 3:
					buf = buf[:hi]
				}
				return true
			}()
			if ok != valid {
				t.Fatalf("window %+v mode %d bounds %d %d %d: accepted %t, Go %t", w, mode, lo, hi, limit, ok, valid)
			}
			if !ok {
				return
			}
			if next.length.min != int64(len(buf)) || next.capacity.min != int64(cap(buf)) || cap(buf) > 0 && &buf[:cap(buf)][0] != &a[next.start.max] {
				t.Fatalf("window %+v disagrees with Go (len %d cap %d)", next, len(buf), cap(buf))
			}
			w = next
		}
	})
}

// FuzzCellHeaders compares symbolic bounds with Go slicing. Give each
// endpoint a possible interval and choose one concrete execution inside
// it. Copies and reslices must preserve every earlier endpoint value.
func FuzzCellHeaders(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.headers", "headers")
	var names [3]*ir.Name
	for i, name := range []string{"low", "high", "max"} {
		names[i] = ir.NewNameAt(pos, pkg.Lookup(name), types.Types[types.TINT])
	}
	view := ir.NewNameAt(pos, pkg.Lookup("view"), types.NewSlice(types.Types[types.TINT]))
	f.Add([]byte{2, 0, 0, 0, 6, 8, 1, 0, 0, 0})
	f.Add([]byte{3, 0, 3, 2, 5, 7, 2, 9, 12, 2, 0, 1, 2, 1, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{1, 0, 1, 1, 4, 4, 0, 0, 0, 0, 3, 0, 2, 2, 3, 4, 0, 6, 7, 1})
	f.Add([]byte{3, 0, 8, 1, 7, 9, 2, 10, 14, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		var a [12]int
		buf := a[:6]
		w := cellWindow{length: fixedSize(6), capacity: fixedSize(12)}
		values := make(map[*cellEndpoint]int64)
		check := func(m cellSize, want int) {
			got := m.constant
			for p := m.terms; p != nil; p = p.prev {
				n, ok := values[p.endpoint]
				if !ok {
					t.Fatal("unknown snapshot")
				}
				if p.subtract {
					got -= n
				} else {
					got += n
				}
			}
			if got != int64(want) || got < m.min || got > m.max {
				t.Fatalf("value %d, interval [%d,%d], Go %d", got, m.min, m.max, want)
			}
		}
		offset := 0
		for len(data) >= 10 {
			mode := data[0] % 4
			var spans [3]indexInterval
			var sample [3]int
			for i := range spans {
				x, y := data[3*i+1]%16, data[3*i+2]%16
				lo, hi := min(x, y), max(x, y)
				spans[i] = interval(uint64(lo), uint64(hi))
				sample[i] = int(lo + data[3*i+3]%(hi-lo+1))
			}
			data = data[10:]
			var low, high, limit ir.Node = names[0], names[1], nil
			op := ir.OSLICE
			switch mode {
			case 0:
				high = nil
			case 2:
				low = nil
			case 3:
				op = ir.OSLICE3
				limit = names[2]
			}
			s := ir.NewSliceExpr(pos, op, nil, low, high, limit)
			proof := func(_ *ir.SliceExpr, i int) (indexInterval, bool) { return spans[i], true }
			var saves []*cellEndpoint
			next, ok := w.sub(s, proof, &saves)
			if !ok {
				return
			}
			for _, e := range saves {
				for i, x := range names {
					if e.expr == x {
						values[e] = int64(sample[i])
					}
				}
			}
			lo, hi, m := sample[0], sample[1], sample[2]
			switch mode {
			case 0:
				buf = buf[lo:]
			case 1:
				buf = buf[lo:hi]
			case 2:
				buf = buf[:hi]
				lo = 0
			case 3:
				buf = buf[lo:hi:m]
			}
			offset += lo
			check(next.start, offset)
			check(next.length, len(buf))
			check(next.capacity, cap(buf))
			if next.elements() > int64(len(a)) {
				t.Fatal("selection exceeds allocation")
			}
			// An unproved subscript may keep an array bounds check only
			// when it has exactly the same failure set as the slice check.
			owner := &cellOwner{dimensions: extent{next.length.min, 12}}
			check := cellInspector{indices: make(cellIndices)}
			check.index(cellBinding{owner: owner, window: &next}, ir.NewIndexExpr(pos, view, names[0]))
			exact := next.start.max == 0 && next.length.min == next.length.max
			if owner.invalid == exact || owner.checkLength != exact {
				t.Fatalf("incorrect residual bounds check for %+v", next)
			}

			w = next
		}
	})
}
