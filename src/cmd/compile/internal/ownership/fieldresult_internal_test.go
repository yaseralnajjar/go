// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Decode the actual export format against an independent layout model.
// Only byte 0, word 8 and the two half words at 16 and 20 have the
// indicated scalar type. Offsets into padding must never be accepted.
func FuzzFieldResultSummary(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.fieldresult", "leaf")
	u8, u32, u64 := types.Types[types.TUINT8], types.Types[types.TUINT32], types.Types[types.TUINT64]
	pair := types.NewArray(u32, 2)
	row := types.NewStruct([]*types.Field{
		types.NewField(pos, pkg.Lookup("A"), u8),
		types.NewField(pos, pkg.Lookup("B"), u64),
		types.NewField(pos, pkg.Lookup("C"), pair),
	})
	const count = 4096
	matrix := types.NewArray(row, count)
	types.CalcSize(matrix)
	if row.Size() != 24 {
		f.Fatal("unexpected row size")
	}
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	typecheck.Target = ir.NewPackage(true)
	var functions []*ir.Func
	for _, typ := range []*types.Type{u8, u64, u32, pair, row, types.Types[types.TINT64], matrix, types.Types[types.TUINT16]} {
		in := types.NewField(pos, pkg.Lookup("p"), types.NewPtr(matrix))
		out := types.NewField(pos, nil, types.NewPtr(typ))
		sig := types.NewSignature(nil, []*types.Field{in}, []*types.Field{out})
		functions = append(functions, ir.NewFunc(pos, pos, pkg.LookupNum("At", len(functions)), sig))
	}
	for i, off := range []uint64{0, 8, 16, 16, 24, 8, 0, 18, 1, 24 * count, 24*count - 4, ^uint64(0)} {
		f.Add(off, uint8(i%8))
	}
	f.Fuzz(func(t *testing.T, offset uint64, flags uint8) {
		k := flags & 7
		fn := functions[k]
		delete(typecheck.Target.OwnershipSummaries, fn)
		mask := flags >> 3
		data := binary.AppendUvarint(nil, offset)
		wire := trailer(1, fieldResult, append(data, mask))
		residue := offset % 24
		valid := [...]bool{residue == 0, residue == 8, residue == 16 || residue == 20, residue == 16, residue == 0, false, false, false}
		want := mask == 0 && offset < 24*count && valid[k]
		err := ReadSummary(strings.NewReader(wire), fn)
		fact, installed := typecheck.Target.OwnershipSummaries[fn]
		if (err == nil) != want || installed != want {
			t.Fatalf("offset %d kind %d mask %d: installed %v, want %v, error %v", offset, k, mask, installed, want, err)
		}
		if want {
			if fact.Result != fieldResult || fact.FieldOffset != offset {
				t.Fatal("lost location")
			}
			var b bytes.Buffer
			WriteSummary(&b, fn)
			if b.String() != wire {
				t.Fatal("changed export record")
			}
		}
	})
}

// Compare propagation from checked imports with following every return
// independently. Seed all local functions with plausible but stale facts:
// the post-lowering check must rediscover the origin from the body.
func FuzzFieldResultGraph(f *testing.F) {
	local, imported := fieldGraph(f, 64)
	facts := make(map[*ir.Func]ir.OwnershipSummary)
	for _, fn := range local {
		facts[fn] = ir.OwnershipSummary{Result: fieldResult, FieldOffset: 8}
	}
	// Two valid fields, an interior byte, and an unknown result.
	for i, offset := range []uint64{0, 8, 1} {
		facts[imported[i]] = ir.OwnershipSummary{Result: fieldResult, FieldOffset: offset}
	}
	pkg := ir.NewPackage(true)
	pkg.OwnershipSummaries = facts
	f.Add([]byte{1, 2, 3, 4})
	f.Add([]byte{1, 2, 0, 1})
	f.Add([]byte{4, 5, 6, 7})
	f.Add([]byte{1, 5, 1, 3})
	f.Fuzz(func(t *testing.T, edges []byte) {
		n := len(edges)
		if n > len(local) {
			return
		}
		next := func(i int) int { return int(edges[i]) % (n + len(imported)) }
		nodes := append(local[:n:n], imported[:]...)
		for i, fn := range local[:n] {
			forwardField(fn, nodes[next(i)])
		}
		fields := fieldResults(pkg, local[:n])
		for i, fn := range local[:n] {
			j := i
			for hops := 0; j < n && hops < n; hops++ {
				j = next(j)
			}
			want := j == n || j == n+1
			if off, ok := fields[fn]; ok != want || ok && off != uint64(j-n)*8 {
				t.Fatalf("edges %v, node %d ends at %d: got offset %d, found %t", edges, i, j, off, ok)
			}
		}
	})
}

func fieldGraph(t testing.TB, n int) (local, imported []*ir.Func) {
	t.Helper()
	initReleaseTestTypes()
	old := types.LocalPkg
	types.LocalPkg = types.NewPkg("test.fieldgraph", "graph")
	t.Cleanup(func() { types.LocalPkg = old })
	leaf := types.NewPkg("test.fieldgraph.leaf", "leaf")
	leaf.Direct = true
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	array := types.NewArray(word, 2)
	types.CalcSize(array)
	in, out := types.NewPtr(array), types.NewPtr(word)
	makeFunc := func(pkg *types.Pkg, i int) *ir.Func {
		p := types.NewField(pos, pkg.Lookup("p"), in)
		r := types.NewField(pos, nil, out)
		sig := types.NewSignature(nil, []*types.Field{p}, []*types.Field{r})
		return ir.NewFunc(pos, pos, pkg.LookupNum("At", i), sig)
	}
	for i := range n {
		fn := makeFunc(types.LocalPkg, i)
		fn.DeclareParams(true)
		local = append(local, fn)
	}
	for i := range 4 {
		imported = append(imported, makeFunc(leaf, i))
	}
	return local, imported
}

func forwardField(fn, to *ir.Func) *ir.CallExpr {
	pos := src.NoXPos
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, to.Nname, ir.Nodes{fn.Dcl[0]})
	call.SetType(fn.Type().Result(0).Type)
	fn.Body = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{call})}
	return call
}

// A long chain must terminate even if lowering replaces its only
// independent proof with a cycle or introduces a hidden computation.
func TestFieldResultChain(t *testing.T) {
	const n = 4096
	local, imported := fieldGraph(t, n)
	fact := ir.OwnershipSummary{Result: fieldResult, FieldOffset: 8}
	pkg := ir.NewPackage(true)
	pkg.OwnershipSummaries = map[*ir.Func]ir.OwnershipSummary{imported[0]: fact}
	for i := range n - 1 {
		forwardField(local[i], local[i+1])
	}
	last := local[n-1]
	call := forwardField(last, imported[0])
	fields := fieldResults(pkg, local)
	if len(fields) != n || fields[local[0]] != 8 {
		t.Fatal("lost the end of the chain")
	}
	for _, fn := range local {
		pkg.OwnershipSummaries[fn] = fact
	}
	call.SetInit(ir.Nodes{ir.NewReturnStmt(src.NoXPos, nil)})
	if len(fieldResults(pkg, local)) != 0 {
		t.Fatal("accepted a hidden initializer")
	}
	forwardField(last, local[n/2])
	if len(fieldResults(pkg, local)) != 0 {
		t.Fatal("accepted a recursive proof")
	}
}

// The imported result addresses a row of three words. Recompute the
// caller's byte interval from the two indices independently. An invalid
// inner index must fail even when it would land inside an adjacent row.
func FuzzFieldResultComposition(f *testing.F) {
	initReleaseTestTypes()
	old := types.LocalPkg
	types.LocalPkg = types.NewPkg("test.composition", "composition")
	f.Cleanup(func() { types.LocalPkg = old })
	leaf := types.NewPkg("test.composition.leaf", "leaf")
	leaf.Direct = true
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	row := types.NewArray(word, 3)
	matrix := types.NewArray(row, 4)
	types.CalcSize(matrix)
	makeFunc := func(pkg *types.Pkg, name string, out *types.Type) *ir.Func {
		in := types.NewField(pos, pkg.Lookup("p"), types.NewPtr(matrix))
		result := types.NewField(pos, nil, types.NewPtr(out))
		return ir.NewFunc(pos, pos, pkg.Lookup(name), types.NewSignature(nil, []*types.Field{in}, []*types.Field{result}))
	}
	imported := makeFunc(leaf, "Row", row)
	caller := makeFunc(types.LocalPkg, "Pick", word)
	caller.DeclareParams(true)
	for _, off := range []uint64{0, 8, 24, 72, 96, ^uint64(0)} {
		for _, i := range []int64{-1, 0, 1, 2, 3} {
			f.Add(off, i, uint8(0))
		}
	}
	for bit := range 6 {
		f.Add(uint64(24), int64(2), uint8(1)<<bit)
	}
	f.Fuzz(func(t *testing.T, off uint64, i int64, flags uint8) {
		p := caller.Dcl[0]
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, imported.Nname, ir.Nodes{p})
		call.SetType(imported.Type().Result(0).Type)
		star := ir.NewStarExpr(pos, call)
		star.SetType(row)
		idx := ir.NewIndexExpr(pos, star, ir.NewInt(pos, i))
		idx.SetType(word)
		idx.SetTypecheck(1)
		addr := ir.NewAddrExpr(pos, idx)
		addr.SetType(caller.Type().Result(0).Type)
		caller.Body = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{addr})}
		hidden := ir.Nodes{ir.NewReturnStmt(pos, nil)}
		if flags&1 != 0 {
			call.SetInit(hidden)
		}
		if flags&2 != 0 {
			star.SetInit(hidden)
		}
		if flags&4 != 0 {
			idx.SetInit(hidden)
		}
		if flags&8 != 0 {
			idx.RType = p
		}
		if flags&16 != 0 {
			call.RType = p
		}
		if flags&32 != 0 {
			addr.SetInit(hidden)
		}
		facts := map[*ir.Func]ir.OwnershipSummary{imported: {Result: fieldResult, FieldOffset: off}, caller: {Result: fieldResult, FieldOffset: 0}}
		pkg := ir.NewPackage(true)
		pkg.OwnershipSummaries = facts
		fields := fieldResults(pkg, []*ir.Func{caller})
		got, ok := fields[caller]
		want := flags&63 == 0 && off%24 == 0 && off < 96 && i >= 0 && i < 3
		if ok != want || ok && got != off+uint64(i)*8 {
			t.Fatalf("offset %d index %d flags %02x: got (%d, %v), want valid %v", off, i, flags, got, ok, want)
		}
	})
}

// Even when their sum happens to name a real word, two offsets need
// separate proofs. The inner address must be the start of a whole row.
func FuzzFieldResultChain(f *testing.F) {
	initReleaseTestTypes()
	old := types.LocalPkg
	types.LocalPkg = types.NewPkg("test.fieldchain", "fieldchain")
	f.Cleanup(func() { types.LocalPkg = old })
	leaf := types.NewPkg("test.fieldchain.leaf", "leaf")
	leaf.Direct = true
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	row := types.NewArray(word, 3)
	matrix := types.NewArray(row, 4)
	types.CalcSize(matrix)
	getter := func(pkg *types.Pkg, name string, in, out *types.Type) *ir.Func {
		p := types.NewField(pos, pkg.Lookup("p"), types.NewPtr(in))
		result := types.NewField(pos, nil, types.NewPtr(out))
		return ir.NewFunc(pos, pos, pkg.Lookup(name), types.NewSignature(nil, []*types.Field{p}, []*types.Field{result}))
	}
	rows := getter(leaf, "Rows", matrix, row)
	col := getter(leaf, "Col", row, word)
	caller := getter(types.LocalPkg, "Pick", matrix, word)
	caller.DeclareParams(true)
	call := func(fn *ir.Func, arg ir.Node) *ir.CallExpr {
		c := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{arg})
		c.SetType(fn.Type().Result(0).Type)
		return c
	}
	for _, a := range []uint64{0, 8, 24, 72, 96, ^uint64(0)} {
		for _, b := range []uint64{0, 1, 8, 16, 24, ^uint64(0)} {
			f.Add(a, b, uint8(0), uint8(0))
		}
	}
	for bit := range 8 {
		f.Add(uint64(24), uint64(8), uint8(1)<<bit, uint8(0x11))
		f.Add(uint64(24), uint64(8), uint8(0), uint8(1)<<bit|0x11)
	}
	f.Fuzz(func(t *testing.T, a, b uint64, flags, locals uint8) {
		caller.Body = nil
		// The layout is independent of whether a call result has a
		// name. Corrupt either declaration and the proof must fail
		// even when the old summary still describes a valid offset.
		bind := func(name string, c *ir.CallExpr, bits uint8) ir.Node {
			if bits == 0 {
				return c
			}
			x := ir.NewNameAt(pos, types.LocalPkg.Lookup(name), c.Type())
			x.Class, x.Curfn = ir.PAUTO, caller
			as := ir.NewAssignStmt(pos, x, c)
			as.Def, x.Defn = true, as
			as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, x)})
			if bits&2 != 0 {
				as.SetInit(ir.Nodes{ir.NewReturnStmt(pos, nil)})
			}
			if bits&4 != 0 {
				x.SetAddrtaken(true)
			}
			if bits&8 != 0 {
				x.Defn = nil
			}
			caller.Body.Append(as)
			return x
		}
		inner := call(rows, caller.Dcl[0])
		outer := call(col, bind("r", inner, locals&15))
		result := bind("v", outer, locals>>4)
		caller.Body.Append(ir.NewReturnStmt(pos, ir.Nodes{result}))
		for i, c := range []*ir.CallExpr{inner, outer} {
			bits := flags >> (4 * i)
			if bits&1 != 0 {
				c.SetInit(ir.Nodes{ir.NewReturnStmt(pos, nil)})
			}
			if bits&2 != 0 {
				c.RType = caller.Dcl[0]
			}
			if bits&4 != 0 {
				c.KeepAlive = []*ir.Name{caller.Dcl[0]}
			}
			if bits&8 != 0 {
				c.GoDefer = true
			}
		}
		facts := map[*ir.Func]ir.OwnershipSummary{
			rows:   {Result: fieldResult, FieldOffset: a},
			col:    {Result: fieldResult, FieldOffset: b},
			caller: {Result: fieldResult, FieldOffset: 0},
		}
		pkg := ir.NewPackage(true)
		pkg.OwnershipSummaries = facts
		got, ok := fieldResults(pkg, []*ir.Func{caller})[caller]
		valid := locals&15 <= 1 && locals>>4 <= 1
		want := valid && flags == 0 && a%24 == 0 && a < 96 && b%8 == 0 && b < 24
		if ok != want || ok && got != a+b {
			t.Fatalf("offsets %d, %d flags %02x locals %02x: got (%d, %v), want valid %v", a, b, flags, locals, got, ok, want)
		}
	})
}
