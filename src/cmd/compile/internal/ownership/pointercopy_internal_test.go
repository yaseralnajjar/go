// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"strconv"
	"testing"
)

func pointerChain(pkg *types.Pkg, n int) *ir.Func {
	pos := src.NoXPos
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), sig)
	for i := 0; i <= n; i++ {
		p := ir.NewNameAt(pos, pkg.Lookup("p"+strconv.Itoa(i)), ptr)
		p.Class, p.Curfn = ir.PAUTO, fn
		fn.Dcl = append(fn.Dcl, p)
		if i == 0 {
			continue
		}
		def := ir.NewAssignStmt(pos, p, fn.Dcl[i-1])
		def.Def, p.Defn = true, def
		def.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, p)})
		fn.Body.Append(def)
	}

	return fn
}

// Read each source after its child. All loans are live at the last
// declaration, which exercises the worst case for a walk per access.
func BenchmarkPointerCopy(b *testing.B) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("bench.chain", "chain")
	word := types.Types[types.TINT]
	for _, n := range []int{8, 32, 128, 512} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			fn := pointerChain(pkg, n)
			for i := n; i >= 0; i-- {
				load := ir.NewStarExpr(pos, fn.Dcl[i])
				load.SetType(word)
				fn.Body.Append(ir.NewAssignStmt(pos, ir.BlankNode, load))
			}
			ck := checker{fn: fn}
			b.ReportAllocs()
			for b.Loop() {
				if m := len(ck.inferReborrows()); m != n {
					b.Fatalf("got %d loans, want %d", m, n)
				}
			}
		})
	}
}

// Generate a chain of pointer copies and a stream of reads and writes.
// Each release ends the innermost loan with a read and resumes its parent.
// The final reads force every copy to borrow rather than consume its
// source. Until release, an access through an ancestor conflicts with
// any write through a live descendant, even one that occurs later.
func FuzzPointerCopy(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.copy", "copy")
	word := types.Types[types.TINT]
	f.Add(byte(1), []byte{0, 1, 2})
	f.Add(byte(2), []byte{0x43, 0x80, 0x42, 0x80, 0x41})
	f.Add(byte(2), []byte{0, 0x43})
	f.Add(byte(4), []byte{0x41, 0x80, 0})
	f.Fuzz(func(t *testing.T, depth byte, input []byte) {
		n := 1 + int(depth)%12
		fn := pointerChain(pkg, n)
		access := func(i int, write bool) {
			load := ir.NewStarExpr(pos, fn.Dcl[i])
			load.SetType(word)
			if write {
				value := ir.NewInt(pos, 1)
				value.SetType(word)
				fn.Body.Append(ir.NewAssignStmt(pos, load, value))
			} else {
				fn.Body.Append(ir.NewAssignStmt(pos, ir.BlankNode, load))
			}
		}
		// Track which sources have been accessed while a child was
		// live and which levels require exclusive access.
		var shared, exclusive uint
		valid := true
		for _, b := range input[:min(len(input), 48)] {
			if n == 0 {
				break
			}
			if b&0x80 != 0 {
				access(n, false)
				n--
				continue
			}
			i := int(b&63) % (n + 1)
			write := b&0x40 != 0
			access(i, write)
			if i < n {
				shared |= 1 << i
				if write {
					valid = false
				}
			}
			if write {
				exclusive |= (1 << i) - 1
			}
		}
		for ; n >= 0; n-- {
			access(n, false)
		}
		valid = valid && shared&exclusive == 0
		ck := checker{fn: fn}
		loans := ck.inferReborrows()
		all := true
		for _, p := range fn.Dcl[1:] {
			if loans[p] != whole(fn.Dcl[0]) {
				all = false
			}
		}
		if all != valid {
			t.Fatalf("depth %d, input %x: inferred all loans %t, want %t", len(fn.Dcl)-1, input, all, valid)
		}
	})
}

// A projection of a pointer copy retains only its own interval once
// the intermediate bindings die. Compare the inferred loans to a flat
// cell number, independently of the compiler's projection arithmetic.
func TestPointerCopyProjection(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.copygrid", "copygrid")
	word := types.Types[types.TINT]
	const rows, cols = 5, 7
	grid := types.NewArray(types.NewArray(word, cols), rows)
	types.CalcSize(grid)
	sig := types.NewSignature(nil, nil, nil)
	// Alternate between direct addresses and calls with independently
	// supplied offsets at each level. Both forms must have the same
	// overlap behavior and retain the original allocation.
	old := typecheck.Target
	t.Cleanup(func() { typecheck.Target = old })
	facts := make(map[*ir.Func]ir.OwnershipSummary)
	typecheck.Target = ir.NewPackage(true)
	typecheck.Target.OwnershipSummaries = facts
	getter := func(name string, in *types.Type) *ir.Func {
		p := types.NewField(pos, pkg.Lookup("input"), types.NewPtr(in))
		result := types.NewField(pos, nil, types.NewPtr(in.Elem()))
		return ir.NewFunc(pos, pos, pkg.Lookup(name), types.NewSignature(nil, []*types.Field{p}, []*types.Field{result}))
	}
	row, col := getter("row", grid), getter("column", grid.Elem())
	check := func(i, j int64, after bool, calls int) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), sig)
		bind := func(name string, rhs ir.Node) *ir.Name {
			typ := types.NewPtr(grid)
			if rhs != nil {
				typ = rhs.Type()
			}
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			if rhs != nil {
				def := ir.NewAssignStmt(pos, x, rhs)
				def.Def, x.Defn = true, def
				def.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, x)})
				fn.Body.Append(def)
			}
			return x
		}
		index := func(x ir.Node, i int64) ir.Node {
			if x.Type().IsPtr() {
				deref := ir.NewStarExpr(pos, x)
				deref.SetType(x.Type().Elem())
				x = deref
			}
			idx := ir.NewIndexExpr(pos, x, ir.NewInt(pos, i))
			idx.SetType(x.Type().Elem())
			idx.SetTypecheck(1)
			return idx
		}
		project := func(x *ir.Name, i int64, getter *ir.Func, call bool) ir.Node {
			t := x.Type().Elem().Elem()
			if call {
				facts[getter] = ir.OwnershipSummary{Result: fieldResult, FieldOffset: uint64(i * t.Size())}
				c := ir.NewCallExpr(pos, ir.OCALLFUNC, getter.Nname, ir.Nodes{x})
				c.SetType(types.NewPtr(t))
				return c
			}
			addr := ir.NewAddrExpr(pos, index(x, i))
			addr.SetType(types.NewPtr(t))
			return addr
		}

		p := bind("p", nil)
		q := bind("q", p)
		r := bind("r", project(q, i/cols, row, calls&1 != 0))
		s := bind("s", project(r, i%cols, col, calls&2 != 0))
		last := bind("last", s)
		load := ir.NewStarExpr(pos, last)
		load.SetType(word)
		read := ir.NewAssignStmt(pos, ir.BlankNode, load)
		write := ir.NewAssignStmt(pos, index(index(p, j/cols), j%cols), ir.NewInt(pos, 1))
		if after {
			fn.Body.Append(read, write)
		} else {
			fn.Body.Append(write, read)
		}
		ck := checker{fn: fn}
		loans := ck.inferReborrows()
		if !after && i == j {
			if _, ok := loans[q]; ok {
				t.Fatalf("missed overlapping store to cell %d, calls %d", i, calls)
			}
			return
		}
		size := word.Size()
		want := loan{root: p, lo: i * size, hi: (i + 1) * size, viaRelay: calls != 0}
		if loans[q] != whole(p) || loans[s] != want || loans[last] != want {
			t.Fatalf("borrow %d, store %d, after %t, calls %d: got %v, want cell %+v", i, j, after, calls, loans, want)
		}
	}
	for i := range int64(rows * cols) {
		for j := range int64(rows * cols) {
			for calls := range 4 {
				check(i, j, false, calls)
				check(i, j, true, calls)
			}
		}
	}
}
