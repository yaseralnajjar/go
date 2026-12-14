// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestPointerSliceAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("pointer.slice.audit", "audit")
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), sig)
	local := func(name string, typ *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		x.Class, x.Curfn = ir.PAUTO, fn
		return x
	}
	call := func(name string, args ...ir.Node) *ir.CallExpr {
		f := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(name), sig)
		return ir.NewCallExpr(pos, ir.OCALLFUNC, f.Nname, args)
	}
	ptr := types.NewPtr(types.Types[types.TUINT8])
	s := local("s", types.NewSlice(ptr))
	p := local("p", ptr)
	base := types.NewField(pos, pkg.Lookup("base"), ptr)
	size := types.NewField(pos, pkg.Lookup("bytes"), types.Types[types.TUINTPTR])
	record := local("record", types.NewStruct([]*types.Field{base, size}))
	record.SetAutoTemp(true)
	field := func(f *types.Field) *ir.SelectorExpr {
		x := ir.NewSelectorExpr(pos, ir.ODOT, record, f.Sym)
		x.Selection = f
		x.SetType(f.Type)
		return x
	}
	data := field(base)
	release := call("ownershipFree", data, field(size))
	test := ir.NewBinaryExpr(pos, ir.ONE, data, ir.NewNilExpr(pos, ptr))
	backing := ir.NewIfStmt(pos, test, ir.Nodes{release}, nil)
	drain := call("ownershipDropPointers", s, ir.NewUintptr(pos, 1))
	wrong := call("ownershipDropPointers", s, ir.NewUintptr(pos, 2))
	birth := ir.NewAssignStmt(pos, s, nil)
	seed := ir.NewAssignStmt(pos, record, nil)
	app := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{s, p})
	app.SetType(s.Type())
	push := ir.NewAssignStmt(pos, s, app)
	clear := ir.NewAssignStmt(pos, p, ir.NewNilExpr(pos, ptr))
	q := local("q", ptr)
	index := ir.NewInt(pos, 0)
	index.SetType(types.Types[types.TINT])
	store := call("ownershipReplacePointer", s, index, q, ir.NewUintptr(pos, 1))
	wrongSize := call("ownershipReplacePointer", s, index, q, ir.NewUintptr(pos, 8))
	reset := ir.NewAssignStmt(pos, q, ir.NewNilExpr(pos, ptr))
	v := local("v", ptr)
	idx := ir.NewIndexExpr(pos, s, index)
	idx.SetType(ptr)
	load := ir.NewAssignStmt(pos, v, idx)
	load.Def = true
	v.Defn = load
	fn.Dcl = append(fn.Dcl, v)
	read := ir.NewAssignStmt(pos, local("dst", ptr), v)
	rebind := ir.NewAssignStmt(pos, v, idx)
	optional := ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{rebind}, nil)
	ret := ir.NewReturnStmt(pos, nil)
	exit := ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{ret}, nil)
	previous := typecheck.Target
	defer func() { typecheck.Target = previous }()
	typecheck.Target = &ir.Package{OwnershipAppends: map[*ir.CallExpr]*ir.Name{app: record}}
	temp := local("temp", ptr)
	temp.SetAutoTemp(true)
	acquire := func(size int64) ir.Node {
		alloc := call("ownershipAlloc", ir.NewUintptr(pos, size))
		alloc.SetType(ptr)
		return ir.NewAssignStmt(pos, temp, alloc)
	}
	inline := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{s, temp})
	inline.SetType(s.Type())
	typecheck.Target.OwnershipAppends[inline] = record
	add := ir.NewAssignStmt(pos, s, inline)
	finish := ir.NewAssignStmt(pos, temp, ir.NewNilExpr(pos, ptr))
	cut := local("cut", types.Types[types.TINT])
	cut.SetAutoTemp(true)
	split := ir.NewAssignStmt(pos, cut, index)
	one := ir.NewAssignStmt(pos, cut, ir.NewInt(pos, 1))
	two := ir.NewAssignStmt(pos, cut, ir.NewInt(pos, 2))
	tail := ir.NewSliceExpr(pos, ir.OSLICE, s, cut, nil, nil)
	tail.SetBounded(true)
	drop := call("ownershipDropPointers", tail, ir.NewUintptr(pos, 1))
	keep := func(high ir.Node) *ir.AssignStmt {
		head := ir.NewSliceExpr(pos, ir.OSLICE, s, nil, high, nil)
		head.SetBounded(true)
		return ir.NewAssignStmt(pos, s, head)
	}
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"keep all", ir.Nodes{birth, seed, push, clear, one, drop, keep(cut), drain, backing}, true},
		{"beyond initialized", ir.Nodes{birth, seed, push, clear, two, drop, keep(cut), drain, backing}, false},
		{"lost length at join", ir.Nodes{birth, seed, ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{push, clear}, nil), one, drop, keep(cut), drain, backing}, false},
		{"stale length", ir.Nodes{birth, seed, push, clear, split, drop, keep(cut), one, drop, keep(cut), drain, backing}, false},
		{"suffix", ir.Nodes{birth, seed, push, clear, split, drop, keep(cut), drain, backing}, true},
		{"uninitialized split", ir.Nodes{birth, seed, push, clear, drop, keep(cut), drain, backing}, false},
		{"different split", ir.Nodes{birth, seed, push, clear, split, drop, keep(index), drain, backing}, false},
		{"uncommitted suffix", ir.Nodes{birth, seed, push, clear, split, drop, drain, backing}, false},
		{"missing suffix", ir.Nodes{birth, seed, push, clear, split, keep(cut), drain, backing}, false},
		{"live suffix", ir.Nodes{birth, seed, push, clear, load, split, drop, keep(cut), read, drain, backing}, false},
		{"fresh temporary", ir.Nodes{birth, seed, acquire(1), add, finish, drain, backing}, true},
		{"uninitialized temporary", ir.Nodes{birth, seed, add, finish, drain, backing}, false},
		{"stale temporary", ir.Nodes{birth, seed, acquire(1), finish, add, finish, drain, backing}, false},
		{"aliased temporary", ir.Nodes{birth, seed, ir.NewAssignStmt(pos, temp, p), add, finish, drain, backing}, false},
		{"undersized allocation", ir.Nodes{birth, seed, acquire(0), add, finish, drain, backing}, false},
		{"conditional temporary", ir.Nodes{birth, seed, ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{acquire(1)}, nil), add, finish, drain, backing}, false},
		{"borrow ends", ir.Nodes{birth, seed, push, clear, load, read, store, reset, drain, backing}, true},
		{"stale borrow", ir.Nodes{birth, seed, push, clear, load, store, reset, read, drain, backing}, false},
		{"new generation", ir.Nodes{birth, seed, push, clear, load, store, reset, rebind, read, drain, backing}, true},
		{"rebind one path", ir.Nodes{birth, seed, push, clear, load, store, reset, optional, read, drain, backing}, false},
		{"replace after rebind", ir.Nodes{birth, seed, push, clear, load, rebind, store, reset, read, drain, backing}, false},
		{"released borrow", ir.Nodes{birth, seed, push, clear, load, drain, backing, read}, false},
		{"replace", ir.Nodes{birth, seed, push, clear, store, reset, drain, backing}, true},
		{"wrong replacement width", ir.Nodes{birth, seed, push, clear, wrongSize, reset, drain, backing}, false},
		{"uncleared replacement", ir.Nodes{birth, seed, push, clear, store, drain, backing}, false},
		{"replacement clears another slot", ir.Nodes{birth, seed, push, clear, store, clear, drain, backing}, false},
		{"late replacement", ir.Nodes{birth, seed, push, clear, drain, backing, store, reset}, false},
		{"transfer", ir.Nodes{birth, seed, push, clear, drain, backing, ret}, true},
		{"empty", ir.Nodes{birth, seed, drain, backing}, true},
		{"missing seed", ir.Nodes{birth, push, clear, drain, backing}, false},
		{"uncleared", ir.Nodes{birth, seed, push, drain, backing}, false},
		{"missing drain", ir.Nodes{birth, seed, backing}, false},
		{"missing backing", ir.Nodes{birth, seed, drain}, false},
		{"wrong width", ir.Nodes{birth, seed, wrong, backing}, false},
		{"duplicate backing", ir.Nodes{birth, seed, drain, backing, backing}, false},
		{"duplicate drain", ir.Nodes{birth, seed, drain, drain, backing}, false},
		{"lost on return", ir.Nodes{birth, seed, exit, drain, backing}, false},
		{"after drop", ir.Nodes{birth, seed, drain, backing, push, clear}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			problem := verifyPointerSlices(fn, map[*ir.Name]*ir.Name{s: record})
			if (problem == "") != tc.valid {
				t.Fatalf("valid=%v, diagnostic %q", tc.valid, problem)
			}
		})
	}
}

// Compare the minimum-length analysis with the exact set of initialized
// lengths on all paths of a small graph. Bit i represents a length of i.
func FuzzPointerCuts(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("pointer.slice.fuzz", "fuzz")
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(types.NewPtr(types.Types[types.TINT])))
	f.Add([]byte{0, 0, 0, 9, 12, 1})
	f.Add([]byte{0, 2, 5})
	f.Add([]byte{0, 0, 3, 5, 4, 8, 3})
	f.Fuzz(func(t *testing.T, ops []byte) {
		flow := forwardFlow{stmt: make(map[*flowPoint]ir.Node), next: make(map[*flowPoint][]*flowPoint)}
		g := flowGraph{forward: &flow}
		entry := new(flowPoint)
		current := entry
		cuts := make(map[*flowPoint]ir.Node)
		lengths := uint64(1)
		valid := true
		for _, op := range ops[:min(len(ops), 48)] {
			p, join := new(flowPoint), new(flowPoint)
			g.edge(current, p)
			g.edge(p, join)
			before := lengths
			k := int64(op >> 3 & 7)
			switch op & 3 {
			case 0:
				app := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{s, ir.NewNilExpr(pos, s.Type().Elem())})
				flow.stmt[p] = ir.NewAssignStmt(pos, s, app)
				lengths <<= 1
			case 1, 2:
				if lengths&((1<<k)-1) != 0 {
					valid = false
				}
				if op&3 == 1 || k == 0 {
					cuts[p] = ir.NewInt(pos, k)
					lengths = 1 << k
				} else {
					cuts[p] = ir.NewBinaryExpr(pos, ir.OSUB, ir.NewUnaryExpr(pos, ir.OLEN, s), ir.NewInt(pos, k))
					lengths >>= k
				}
			case 3:
				flow.stmt[p] = ir.NewAssignStmt(pos, s, nil)
				lengths = 1
			}
			if op&4 != 0 {
				g.edge(current, join)
				lengths |= before
			}
			current = join
		}
		if got := validPointerCuts(&flow, entry, s, cuts); got != valid {
			t.Fatalf("validPointerCuts = %t, want %t for %x", got, valid, ops)
		}
	})
}

// Enumerate the reachable slot identities as a bit set. Bit zero denotes
// an absent or retired value. Each remaining bit represents one of the
// three initialized objects, including where an unknown index might land.
func FuzzElementUses(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("element.use.fuzz", "fuzz")
	ptr := types.NewPtr(types.Types[types.TINT])
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(ptr))
	q := ir.NewNameAt(pos, pkg.Lookup("q"), ptr)
	i := ir.NewNameAt(pos, pkg.Lookup("i"), types.Types[types.TINT])
	sig := types.NewSignature(nil, nil, nil)
	replace := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipReplacePointer"), sig)
	drop := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipDropPointers"), sig)
	f.Add([]byte{0, 1, 2})
	f.Add([]byte{0, 1, 16, 2})
	f.Add([]byte{4, 1, 18, 12, 5, 2})
	f.Fuzz(func(t *testing.T, ops []byte) {
		flow := forwardFlow{stmt: make(map[*flowPoint]ir.Node), next: make(map[*flowPoint][]*flowPoint)}
		g := flowGraph{forward: &flow}
		entry := new(flowPoint)
		current := entry
		live := uint8(1)
		valid := true
		for _, op := range ops[:min(64, len(ops))] {
			p, join := new(flowPoint), new(flowPoint)
			g.edge(current, p)
			g.edge(p, join)
			k := op >> 2 & 3
			mask := uint8(2 << k)
			var index ir.Node = ir.NewInt(pos, int64(k))
			if k == 3 {
				index = i
				mask = 14
			}
			before := live
			switch op & 3 {
			case 0:
				flow.stmt[p] = ir.NewAssignStmt(pos, q, ir.NewIndexExpr(pos, s, index))
				live = mask
			case 1:
				flow.stmt[p] = ir.NewCallExpr(pos, ir.OCALLFUNC, replace.Nname, ir.Nodes{s, index, nil, nil})
				if live&mask != 0 {
					live |= 1
					if k != 3 {
						live &^= mask
					}
				}
			case 2:
				p.uses = []flowAccess{{loan: loan{root: q}}}
				valid = valid && live&1 == 0
			case 3:
				flow.stmt[p] = ir.NewCallExpr(pos, ir.OCALLFUNC, drop.Nname, ir.Nodes{s, nil})
				live = 1
			}
			if op&16 != 0 {
				g.edge(current, join)
				live |= before
			}
			current = join
		}
		if got := validElementUses(&g, entry, q); got != valid {
			t.Fatalf("validElementUses=%t, want %t for %x", got, valid, ops)
		}
	})
}
