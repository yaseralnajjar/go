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

// Alter the already checked body, keeping the original identities in
// the audit record. Exercise the IR handed to the verifier directly so
// a source diagnostic cannot mask an error in the forward proof.
func TestEntryAuditPresence(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("entry.audit", "audit")
	word, boolean := types.Types[types.TINT], types.Types[types.TBOOL]
	ptr := types.NewPtr(word)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), types.NewSignature(nil, nil, nil))
	local := func(name string, typ *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		x.Class, x.Curfn = ir.PAUTO, fn
		return x
	}
	m := local("m", types.NewMap(word, ptr))
	v, ok := local("v", ptr), local("ok", boolean)
	other := local("ok", boolean)
	key := func(k int64) ir.Node { x := ir.NewInt(pos, k); x.SetType(word); return x }
	idx := ir.NewIndexExpr(pos, m, key(0))
	idx.SetOp(ir.OINDEXMAP)
	idx.SetType(ptr)
	idx.SetTypecheck(1)
	lookup := ir.NewAssignStmt(pos, v, idx)
	lookup.Def = true

	x, y := local("x", ptr), local("y", boolean)
	read := ir.NewAssignListStmt(pos, ir.OAS2MAPR, ir.Nodes{x, y}, ir.Nodes{idx})
	read.Def = true
	result := ir.NewConvExpr(pos, ir.OCONVNOP, ptr, x)
	result.SetInit(ir.Nodes{read})
	pair := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{v, ok}, ir.Nodes{result, y})
	pair.Def = true
	ok.Defn = pair

	zero := ir.NewNilExpr(pos, ptr)
	present := ir.NewBinaryExpr(pos, ir.ONE, v, zero)
	absent := ir.NewBinaryExpr(pos, ir.OEQ, zero, v)
	load := ir.NewStarExpr(pos, v)
	load.SetType(word)
	load.SetTypecheck(1)
	printValue := ir.NewCallExpr(pos, ir.OPRINTLN, nil, ir.Nodes{load})
	use := ir.Nodes{printValue}
	positive := ir.NewBinaryExpr(pos, ir.OGT, load, ir.NewInt(pos, 0))
	positive.SetType(boolean)
	check := ir.NewLogicalExpr(pos, ir.OANDAND, ok, positive)
	inverted := ir.NewUnaryExpr(pos, ir.ONOT, check)
	set := ir.NewAssignStmt(pos, ok, ir.NewBool(pos, true))
	hidden := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	hidden.KeepAlive = []*ir.Name{v}
	remove := func(key ir.Node) *ir.CallExpr { return ir.NewCallExpr(pos, ir.ODELETE, nil, ir.Nodes{m, key}) }
	same := remove(key(0))
	distinct := remove(key(1))
	dynamic := remove(local("k", word))
	kept := remove(key(1))
	kept.KeepAlive = []*ir.Name{m}

	for _, tc := range []struct {
		name          string
		def           ir.Node
		gap           ir.Nodes
		cond          ir.Node
		yes, no, tail ir.Nodes
		valid         bool
	}{
		{"distinct key", lookup, ir.Nodes{distinct}, present, use, nil, nil, true},
		{"same key", lookup, ir.Nodes{same}, present, use, nil, nil, false},
		{"unknown key", lookup, ir.Nodes{dynamic}, present, use, nil, nil, false},
		{"hidden table", lookup, ir.Nodes{kept}, present, use, nil, nil, false},
		{"changed key", pair, nil, ok, ir.Nodes{distinct, same, printValue}, nil, nil, false},
		{"nil", lookup, nil, present, use, nil, nil, true},
		{"reversed", lookup, nil, absent, nil, use, nil, true},
		{"swapped branches", lookup, nil, absent, use, nil, nil, false},
		{"pretest", lookup, use, present, nil, nil, nil, false},
		{"after join", lookup, nil, present, nil, nil, use, false},
		{"hidden", lookup, ir.Nodes{hidden}, present, use, nil, nil, false},
		{"status", pair, nil, ok, use, nil, nil, true},
		{"negated", pair, nil, inverted, nil, use, nil, true},
		{"short circuit", pair, nil, check, use, nil, nil, true},
		{"wrong short circuit", pair, nil, ir.NewLogicalExpr(pos, ir.OOROR, ok, positive), nil, nil, nil, false},
		{"wrong status", pair, nil, other, use, nil, nil, false},
		{"overwrite", pair, ir.Nodes{set}, ok, use, nil, nil, false},
		{"conditional overwrite", pair, ir.Nodes{ir.NewIfStmt(pos, other, ir.Nodes{set}, nil)}, ok, use, nil, nil, false},
		{"bypass", pair, ir.Nodes{ir.NewIfStmt(pos, other, use, nil)}, ok, use, nil, nil, false},
		{"early return", pair, ir.Nodes{ir.NewIfStmt(pos, other, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil)}, ok, use, nil, nil, true},
		{"wrong exit", pair, nil, ok, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil, use, false},
		{"compare", pair, nil, ir.NewBinaryExpr(pos, ir.OEQ, ir.NewBool(pos, false), ok), nil, use, nil, true},
		{"flip", pair, nil, ir.NewBinaryExpr(pos, ir.ONE, ok, ir.NewBool(pos, true)), use, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v.Defn = tc.def
			gate := ir.NewIfStmt(pos, tc.cond, tc.yes, tc.no)
			b := entryBinding{stmt: gate, value: v, table: m}
			if tc.def == pair {
				b.status = ok
			}
			fn.Body = ir.Nodes{tc.def}
			fn.Body.Append(tc.gap...)
			fn.Body.Append(gate)
			fn.Body.Append(tc.tail...)
			if got := verifyEntries(fn, []entryBinding{b}); got != tc.valid {
				t.Fatalf("valid = %v, want %v", got, tc.valid)
			}
		})
	}
}

// Model the possible results on a missing key without constructing a
// graph. Each additional operand can be true or false independently.
// A reachable read is invalid even if its result cannot affect the arm.
func FuzzEntryGuard(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("entry.guard", "guard")
	flag := types.Types[types.TBOOL]
	v := ir.NewNameAt(pos, pkg.Lookup("v"), types.NewPtr(flag))
	status := ir.NewNameAt(pos, pkg.Lookup("ok"), flag)
	other := ir.NewNameAt(pos, pkg.Lookup("flag"), flag)
	load := ir.NewStarExpr(pos, v)
	load.SetType(flag)
	load.SetTypecheck(1)
	use := ir.NewCallExpr(pos, ir.OPRINTLN, nil, ir.Nodes{load})
	f.Add(byte(0), []byte{1, 2, 0})
	f.Add(byte(15), []byte{4, 1, 2, 3})
	f.Add(byte(34), []byte{3, 0})
	f.Add(byte(65), []byte{2, 4})
	f.Fuzz(func(t *testing.T, mode byte, data []byte) {
		b := entryBinding{value: v, status: status}
		var cond ir.Node = status
		miss := false
		if mode&1 != 0 || mode&2 != 0 {
			var x, y ir.Node = status, ir.NewBool(pos, mode&4 != 0)
			if mode&1 != 0 {
				x, y = v, ir.NewNilExpr(pos, v.Type())
				b.status = nil
				miss = true
			} else {
				miss = mode&4 == 0
			}
			if mode&8 != 0 {
				x, y = y, x
			}
			op := ir.OEQ
			if mode&16 != 0 {
				op = ir.ONE
				miss = !miss
			}
			cond = ir.NewBinaryExpr(pos, op, x, y)
		}
		yes, no := miss, !miss
		invalid := false
		for _, code := range data[:min(len(data), 32)] {
			kind := code % 5
			if kind == 4 {
				cond = ir.NewUnaryExpr(pos, ir.ONOT, cond)
				yes, no = no, yes
				continue
			}
			var operand ir.Node = ir.NewNameAt(pos, other.Sym(), flag)
			if kind >= 2 {
				operand = load
			}
			if kind%2 == 0 {
				cond = ir.NewLogicalExpr(pos, ir.OANDAND, cond, operand)
				invalid = invalid || yes && operand == load
				no = true
			} else {
				cond = ir.NewLogicalExpr(pos, ir.OOROR, cond, operand)
				invalid = invalid || no && operand == load
				yes = true
			}
		}
		var then, els ir.Nodes
		if mode&32 != 0 {
			then = ir.Nodes{use}
			invalid = invalid || yes
		}
		if mode&64 != 0 {
			els = ir.Nodes{use}
			invalid = invalid || no
		}
		b.stmt = ir.NewIfStmt(pos, cond, then, els)
		g := newForwardGraph()
		g.uses[v], g.uses[status] = nil, nil
		gate := g.stmt(b.stmt, new(flowPoint), flowTargets{})
		def := new(flowPoint)
		g.edge(def, gate)
		if got := g.validEntry(b, def, def, gate, nil, false); got == invalid {
			t.Fatalf("mode %d operands %x: valid = %v, want %v", mode, data, got, !invalid)
		}
	})
}

// Model copies in declaration order. Give each binding the same spelling
// to make shadowed locals indistinguishable by symbol. Any write or
// exposure of an address removes the proof for all downstream copies.
func FuzzEntryKeys(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("entry.keys", "keys")
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	table := types.NewMap(word, ptr)
	for _, data := range [][]byte{{1}, {0, 0, 0, 0}, {2, 0, 4, 1, 0}, {8, 1, 2, 4, 0}, {4, 2, 8, 1, 1, 1}} {
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), types.NewSignature(nil, nil, nil))
		local := func(name string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			return x
		}
		literal := func(n int64) ir.Node {
			v := ir.NewInt(pos, n)
			v.SetType(word)
			return v
		}
		m := local("m", table)
		type query struct {
			index    *ir.IndexExpr
			remove   *ir.CallExpr
			original *ir.Name
			known    bool
			value    int64
		}
		var queries []query
		var prev *ir.Name
		var value int64
		known := false
		for i, code := range data[:min(len(data), 24)] {
			name := local("k", word)
			var rhs ir.Node
			if i == 0 || code&1 != 0 {
				value = int64(int8(code))
				rhs = literal(value)
				known = true
			} else {
				rhs = prev
			}
			as := ir.NewAssignStmt(pos, name, rhs)
			as.Def = true
			name.Defn = as
			fn.Body.Append(as)
			if code&2 != 0 {
				fn.Body.Append(ir.NewAssignStmt(pos, name, literal(1000)))
			}
			if code&4 != 0 {
				name.SetAddrtaken(true)
			}
			if code&8 != 0 {
				fn.Body.Append(ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{name}, ir.Nodes{literal(2000)}))
			}
			known = known && code&14 == 0
			idx := ir.NewIndexExpr(pos, m, name)
			idx.SetOp(ir.OINDEXMAP)
			idx.SetType(ptr)
			remove := ir.NewCallExpr(pos, ir.ODELETE, nil, ir.Nodes{m, name})
			fn.Body.Append(ir.NewAssignStmt(pos, local("out", ptr), idx), remove)
			queries = append(queries, query{idx, remove, name, known, value})
			prev = name
		}
		foldEntryKeys(fn)
		for i, q := range queries {
			for _, v := range []ir.Node{q.index.Index, q.remove.Args[1]} {
				if q.known {
					if v.Op() != ir.OLITERAL || v.Type() != word || ir.Int64Val(v) != q.value {
						t.Fatalf("key %d: want %d", i, q.value)
					}
				} else if v != q.original {
					t.Fatalf("variable key %d replaced", i)
				}
			}
		}
	})
}
