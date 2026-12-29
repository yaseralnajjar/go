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

// Compare the graph verifier with a linear interpreter on both paths.
// The interpreter knows only that the two slots start live, an explicit
// clear can be followed by more stores, and the map must end first.
func FuzzMapKeyLifetime(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{0, 1}, []byte{2}, []byte{3, 4})
	f.Add([]byte{3, 4, 5}, []byte{}, []byte{3, 4})
	f.Add([]byte{3}, []byte{}, []byte{4})
	f.Add([]byte{2, 4}, []byte{4, 3}, []byte{})
	f.Add([]byte{3, 0, 4}, []byte{3, 4, 1}, []byte{})
	f.Add([]byte{3, 6}, []byte{7, 4}, []byte{})
	pos := src.NoXPos
	pkg := types.NewPkg("key.audit", "audit")
	ptr := types.NewPtr(types.Types[types.TINT64])
	table := types.NewMap(ptr, types.Types[types.TINT])
	factory := ir.NewFunc(pos, pos, pkg.Lookup("fresh"), types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, ptr)}))
	fn := ir.NewFunc(pos, pos, pkg.Lookup("use"), types.NewSignature(nil, nil, nil))
	bind := func(name string, t *types.Type, rhs ir.Node) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(name), t)
		x.Class, x.Curfn = ir.PAUTO, fn
		rhs.SetType(t)
		as := ir.NewAssignStmt(pos, x, rhs)
		as.Def = true
		x.Defn = as
		return x
	}
	p := bind("p", ptr, ir.NewCallExpr(pos, ir.OCALLFUNC, factory.Nname, nil))
	m := bind("m", table, ir.NewMakeExpr(pos, ir.OMAKEMAP, ir.NewInt(pos, 0), nil))
	fn.Dcl = []*ir.Name{p, m}
	clear := ir.NewUnaryExpr(pos, ir.OCLEAR, m)
	wrong := ir.NewUnaryExpr(pos, ir.OLEN, m)
	keys := &ir.OwnershipMapKeys{Drops: map[*ir.UnaryExpr]bool{clear: true, wrong: true}}
	keys.Uses = map[*ir.Name]bool{p: true}
	tables := map[*ir.Name]*ir.OwnershipMapKeys{m: keys}
	ops := []ir.Node{
		auditRuntimeCall("readMap", m),
		auditRuntimeCall("readPointer", p),
		ir.NewUnaryExpr(pos, ir.OCLEAR, m),
		clear,
		auditRuntimeCall("ownershipFree", p, ir.NewUintptr(pos, 8)),
		ir.NewReturnStmt(pos, nil),
		auditRuntimeCall("ownershipFree", p, ir.NewUintptr(pos, 4)),
		wrong,
	}
	body := func(code []byte) ir.Nodes {
		var out ir.Nodes
		for _, b := range code {
			out = append(out, ops[int(b)%len(ops)])
		}
		return out
	}
	valid := func(arm, tail []byte) bool {
		key, table := true, true
		for _, seq := range [][]byte{arm, tail} {
			for _, b := range seq {
				switch int(b) % len(ops) {
				case 0, 2:
					if !table {
						return false
					}
				case 1:
					if !key {
						return false
					}
				case 3:
					if !table {
						return false
					}
					table = false
				case 4:
					if !key || table {
						return false
					}
					key = false
				case 5:
					return !key && !table
				default:
					return false
				}
			}
		}
		return !key && !table
	}
	f.Fuzz(func(t *testing.T, left, right, tail []byte) {
		if len(left)+len(right)+len(tail) > 48 {
			return
		}
		old := typecheck.Target
		typecheck.Target = ir.NewPackage(true)
		typecheck.Target.OwnershipSummaries = map[*ir.Func]ir.OwnershipSummary{factory: {Result: freshResult}}
		defer func() { typecheck.Target = old }()
		branch := ir.NewIfStmt(pos, ir.NewBool(pos, true), body(left), body(right))
		fn.Body = append(ir.Nodes{p.Defn, m.Defn, branch}, body(tail)...)
		problem := verifyKeyLifetimes(fn, tables, nil)
		if want := valid(left, tail) && valid(right, tail); (problem == "") != want {
			t.Fatalf("left %x right %x tail %x: want valid %t, problem %q", left, right, tail, want, problem)
		}
	})
}

// A valid conversion for one table cannot authorize another table,
// another owner of the same type or a different allocation size.
func TestLocalIdentityOrdering(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("key.order", "order")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("use"), types.NewSignature(nil, nil, nil))
	ptr := types.NewPtr(types.Types[types.TINT64])
	table := types.NewMap(ptr, types.Types[types.TINT])
	name := func(s string, typ *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(s), typ)
		x.Class, x.Curfn = ir.PAUTO, fn
		return x
	}
	m, n := name("m", table), name("n", table)
	p, q := name("p", ptr), name("q", ptr)
	size := ir.NewUintptr(pos, 8)
	field := func(t *types.Type) *types.Field { return types.NewField(pos, nil, t) }
	sig := types.NewSignature(nil, []*types.Field{field(size.Type())}, []*types.Field{field(ptr)})
	alloc := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipAlloc"), sig)
	var call *ir.CallExpr
	for _, x := range []*ir.Name{q, p} {
		call = ir.NewCallExpr(pos, ir.OCALLFUNC, alloc.Nname, ir.Nodes{size})
		call.SetType(ptr)
		as := ir.NewAssignStmt(pos, x, call)
		as.Def = true
		x.Defn = as
	}
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	if !recordLocalKey(typecheck.Target, m, p, false) {
		t.Fatal("local key not recorded")
	}
	key := func(p *ir.Name) ir.Node { return ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], p) }
	if !ValidPointerMapKey(fn, m, key(p)) || ValidPointerMapKey(fn, n, key(p)) || ValidPointerMapKey(fn, m, key(q)) {
		t.Fatal("key must match the exact table and owner")
	}
	if ValidMapWrite(m, key(p)) {
		t.Fatal("query upgraded to a store")
	}
	// The frame audit sees the unconverted operand. Substituting
	// another table, a store or a deferred delete invalidates the loan.
	index := ir.NewIndexExpr(pos, m, p)
	index.SetOp(ir.OINDEXMAP)
	if !frameMapKey(p, index, false) || frameMapKey(q, index, false) {
		t.Fatal("wrong frame key")
	}
	index.X = n
	if frameMapKey(p, index, false) {
		t.Fatal("changed frame table accepted")
	}
	index.X = m
	index.Assigned = true
	if frameMapKey(p, index, false) {
		t.Fatal("frame read upgraded to store")
	}
	del := ir.NewCallExpr(pos, ir.ODELETE, nil, ir.Nodes{m, p})
	if !frameMapKey(p, del, false) {
		t.Fatal("missing frame key for delete")
	}
	del.GoDefer = true
	if frameMapKey(p, del, false) {
		t.Fatal("deferred removal accepted")
	}
	if !recordLocalKey(typecheck.Target, m, p, true) || !recordLocalKey(typecheck.Target, m, p, false) || !ValidMapWrite(m, key(p)) {
		t.Fatal("later query lost an earlier store")
	}
	if !frameMapKey(p, index, false) || !framePointer(call, false) {
		t.Fatal("missing frame key for store")
	}
	// The runtime allocation is valid only as the initializer
	// of the recorded owner, even if another call is identical.
	def := p.Defn.(*ir.AssignStmt)
	a := fixedAudit{owners: map[*ir.Name]frameOwner{p: {def: def, bytes: 8}}}
	if !a.uses(call, def) {
		t.Fatalf("recorded allocation rejected: %s", a.problem)
	}
	if a.uses(call, ir.NewAssignStmt(pos, p, call)) || a.problem == "" {
		t.Fatal("untracked allocation accepted")
	}
	call.Args[0] = ir.NewUintptr(pos, 1)
	if ValidPointerMapKey(fn, m, key(p)) || framePointer(call, false) {
		t.Fatal("changed allocation size accepted")
	}
	call.Args[0] = size
	call.GoDefer = true
	if ValidPointerMapKey(fn, m, key(p)) || framePointer(call, false) {
		t.Fatal("deferred allocation accepted")
	}
}
