// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Inputs to a helper can exchange positions at every call. Enumerate
// reachability independently on pairs of (function, parameter) rather
// than copying the compiler's backwards propagation of key origins.
func FuzzRetainedKeyGraph(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{1, 2, 3, 0}, byte(1))
	f.Add([]byte{9, 2, 11, 0}, byte(4))
	f.Add([]byte{8, 8, 9, 10}, byte(2))
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 0}, byte(0))
	pos := src.NoXPos
	pkg := types.NewPkg("map.graph", "graph")
	old := types.LocalPkg
	types.LocalPkg = pkg
	defer func() { types.LocalPkg = old }()
	ptr := types.NewPtr(types.Types[types.TINT])
	table := types.NewMap(ptr, types.Types[types.TINT])
	f.Fuzz(func(t *testing.T, edges []byte, mask byte) {
		const size = 8
		if len(edges) > size*size {
			return
		}
		var funcs [size]*ir.Func
		p := ir.NewPackage(true)
		p.OwnershipMapArgs = make(map[*ir.CallExpr][]ir.OwnershipMapArg)
		var stores []keyStore
		writes := make(map[*ir.Name]bool)
		for i := range funcs {
			sig := types.NewSignature(nil, []*types.Field{types.NewField(pos, pkg.Lookup("m"), table), types.NewField(pos, pkg.Lookup("a"), ptr), types.NewField(pos, pkg.Lookup("b"), ptr)}, nil)
			fn := ir.NewFunc(pos, pos, pkg.Lookup(string(rune('A'+i))), sig)
			fn.DeclareParams(true)
			funcs[i] = fn
			m := fn.Dcl[0]
			writes[m] = true // a map can be cleared even when it retains nothing
			if mask>>i&1 != 0 {
				stores = append(stores, keyStore{m, fn.Dcl[1]})
			}
		}
		var reach [2 * size]uint16
		for i := range reach {
			reach[i] = 1 << i
		}
		for j, e := range edges {
			from, to := j%size, int(e&7)
			fn, target := funcs[from], funcs[to]
			swapped := int(e >> 3 & 1)
			m := fn.Dcl[0]
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, ir.Nodes{m, fn.Dcl[1+swapped], fn.Dcl[2-swapped]})
			fn.Body = append(fn.Body, call)
			p.OwnershipMapArgs[call] = []ir.OwnershipMapArg{{Map: m, Target: target.Nname, Index: 0}}
			for k := range 2 {
				reach[2*from+k] |= 1 << (2*to + (k ^ swapped))
			}
		}
		for k := range reach {
			for i := range reach {
				if reach[i]>>k&1 != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		for _, fn := range funcs {
			fn.Body.Append(ir.NewReturnStmt(pos, nil))
		}
		recordSummaries(p, funcs[:], writes, nil)
		recordKeyEffects(p, funcs[:], stores)
		var kept uint16
		for i := range size {
			if mask>>i&1 != 0 {
				kept |= 1 << (2 * i)
			}
		}
		for i, fn := range funcs {
			var want []int
			for j := range 2 {
				if reach[2*i+j]&kept != 0 {
					want = append(want, j+1)
				}
			}
			keys, ok := p.OwnershipSummaries[fn].RetainedKeys[0]
			if !ok || !slices.Equal(keys, want) {
				t.Fatalf("function %d, edges %x, stores %08b: got %v, want %v", i, edges, mask, keys, want)
			}
		}
	})
}

// The only valid extensions for this signature have one row (map 1)
// and a subset of {0,3} in increasing order. Parameter 2 has a different
// pointer type. The checked encoding must round trip byte for byte.
func FuzzRetainedKeySummary(f *testing.F) {
	initReleaseTestTypes()
	valid := []string{"\x01\x01\x00", "\x01\x01\x01\x00", "\x01\x01\x01\x03", "\x01\x01\x02\x00\x03"}
	for _, s := range valid {
		f.Add(s)
	}
	for _, s := range []string{"", "\x00", "\x01\x01\x01\x02", "\x01\x01\x02\x03\x00", "\x01\x01\x02\x03\x03", "\x81\x00\x01\x00", "\x02\x01\x00\x01\x00"} {
		f.Add(s)
	}
	pos := src.NoXPos
	pkg := types.NewPkg("map.summary", "summary")
	ptr := types.NewPtr(types.Types[types.TINT])
	table := types.NewMap(ptr, types.Types[types.TINT])
	params := []*types.Field{types.NewField(pos, pkg.Lookup("a"), ptr), types.NewField(pos, pkg.Lookup("m"), table), types.NewField(pos, pkg.Lookup("b"), types.NewPtr(types.Types[types.TBOOL])), types.NewField(pos, pkg.Lookup("c"), ptr)}
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Save"), types.NewSignature(nil, params, nil))
	f.Fuzz(func(t *testing.T, tail string) {
		old := typecheck.Target
		typecheck.Target = ir.NewPackage(true)
		defer func() { typecheck.Target = old }()
		wire := trailer(4, 0, []byte{13}) + tail
		err := ReadSummary(strings.NewReader(wire), fn)
		_, saved := typecheck.Target.OwnershipSummaries[fn]
		want := slices.Contains(valid, tail)
		if (err == nil) != want || saved != want {
			t.Fatalf("extension %x: error %v, saved %v, want %v", tail, err, saved, want)
		}
		if saved {
			var encoded bytes.Buffer
			WriteSummary(&encoded, fn)
			if encoded.String() != wire {
				t.Fatalf("round trip %x, want %x", encoded.Bytes(), wire)
			}
		}
	})
}

// A writer and its caller both retain only the first of two identical
// pointer types. A changed call operand or a retargeted store must not
// substitute the other pointer after the effects are frozen.
func TestRetainedKeyOrdering(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("map.order", "order")
	ptr := types.NewPtr(types.Types[types.TINT])
	table := types.NewMap(ptr, types.Types[types.TINT])
	makeFunc := func(name string) *ir.Func {
		sig := types.NewSignature(nil, []*types.Field{types.NewField(pos, pkg.Lookup("m"), table), types.NewField(pos, pkg.Lookup("p"), ptr), types.NewField(pos, pkg.Lookup("q"), ptr)}, nil)
		fn := ir.NewFunc(pos, pos, pkg.Lookup(name), sig)
		fn.DeclareParams(true)
		saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ReadOnly: []byte{6}, RetainedKeys: map[int][]int{0: {1}}})
		return fn
	}
	parent, child := makeFunc("forward"), makeFunc("store")
	m, p, q := parent.Dcl[0], parent.Dcl[1], parent.Dcl[2]
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, child.Nname, ir.Nodes{m, p, q})
	arg := ir.OwnershipMapArg{Target: child.Nname, Map: m, Index: 0}
	key := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], p)
	if !ValidMapArgument(parent, call, arg) || !ValidMapWrite(m, key) {
		t.Fatal("lost key origin")
	}
	call.Args[1], call.Args[2] = q, p
	key.X = q
	if ValidMapArgument(parent, call, arg) || ValidMapWrite(m, key) {
		t.Fatal("accepted a different key")
	}
	call.Args[1] = p
	key.X = p
	saveSummary(typecheck.Target, parent, ir.OwnershipSummary{ReadOnly: []byte{7}})
	if ValidMapArgument(parent, call, arg) || ValidMapWrite(m, key) || ValidMapWrite(m, nil) {
		t.Fatal("accepted a write through a shared borrow")
	}
}
