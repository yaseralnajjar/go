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

// Mutate the emitted IR independently of the source checker. A count of
// allocations and releases alone cannot detect releasing the wrong owner.
func TestReplacementAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("replacement.test", "replacement")
	ptr := types.NewPtr(types.Types[types.TINT64])
	name := func(s string, temp bool) *ir.Name {
		n := ir.NewNameAt(pos, pkg.Lookup(s), ptr)
		n.Class = ir.PAUTO
		n.SetAutoTemp(temp)
		return n
	}
	p, q := name("p", false), name("q", false)
	a, b, old := name("a", true), name("b", true), name("old", true)
	field := func(t *types.Type) *types.Field { return types.NewField(pos, nil, t) }
	fresh := ir.NewFunc(pos, pos, pkg.Lookup("fresh"), types.NewSignature(nil, nil, []*types.Field{field(ptr)}))
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, fresh.Nname, nil)
	call.SetType(ptr)
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{
		field(ptr), field(types.Types[types.TUINTPTR]),
	}, nil))
	drop := func(v *ir.Name, size int64) ir.Node {
		return ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{v, ir.NewUintptr(pos, size)})
	}
	set := func(x, y ir.Node) ir.Node { return ir.NewAssignStmt(pos, x, y) }

	// An earlier defer can retain only the displaced generation.
	store := ir.NewAssignStmt(pos, p, call)
	keep := ir.Nodes{set(a, call), set(old, p), set(p, a)}
	check := func(body ir.Nodes, slot *ir.Name) string {
		return verifyReplacement(store, ir.Nodes{p}, ir.Nodes{call}, body, slot, nil)
	}
	if msg := check(keep, old); msg != "" {
		t.Fatal(msg)
	}
	if check(keep, a) == "" || check(keep, nil) == "" || check(append(keep, drop(old, 8)), old) == "" {
		t.Fatal("retained generation was not independently verified")
	}

	t.Run("conditional release", func(t *testing.T) {
		guard := func(op ir.Op, test, release *ir.Name) ir.Node {
			nonNil := ir.NewBinaryExpr(pos, op, test, ir.NewNilExpr(pos, ptr))
			return ir.NewIfStmt(pos, nonNil, ir.Nodes{drop(release, 8)}, nil)
		}
		check := func(last ir.Node) string {
			return verifyReplacement(store, ir.Nodes{p}, ir.Nodes{call}, append(keep, last), nil, map[ir.Node]bool{p: true})
		}
		if msg := check(guard(ir.ONE, old, old)); msg != "" {
			t.Fatal(msg)
		}
		for _, bad := range []ir.Node{drop(old, 8), guard(ir.OEQ, old, old), guard(ir.ONE, p, old), guard(ir.ONE, old, a)} {
			if check(bad) == "" {
				t.Fatal("invalid conditional drop accepted")
			}
		}
	})
	// p, q = q, fresh(). Only the old generation of p is retired.
	src := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{p, q}, ir.Nodes{q, call})
	read, acquire := set(a, q), set(b, call)
	save, first, second := set(old, p), set(p, a), set(q, b)
	release := drop(old, 8)
	valid := ir.Nodes{read, acquire, save, first, second, release}
	if msg := verifyReplacement(src, src.Lhs, src.Rhs, valid, nil, nil); msg != "" {
		t.Fatal(msg)
	}
	for _, tc := range []struct {
		name string
		body ir.Nodes
	}{
		{"missing release", valid[:5]},
		{"double release", append(valid, release)},
		{"release before final store", ir.Nodes{read, acquire, save, first, release, second}},
		{"stale snapshot", ir.Nodes{read, acquire, first, save, second, release}},
		{"reordered operands", ir.Nodes{acquire, read, save, first, second, release}},
		{"missing operand", ir.Nodes{read, save, first, second, release}},
		{"missing store", ir.Nodes{read, acquire, save, first, release}},
		{"reordered stores", ir.Nodes{read, acquire, save, second, first, release}},
		{"duplicate transfer", ir.Nodes{read, acquire, save, first, set(q, a), release}},
		{"overwrite temporary", ir.Nodes{read, acquire, set(a, p), first, second, release}},
		{"wrong size", ir.Nodes{read, acquire, save, first, second, drop(old, 16)}},
		{"free survivor", ir.Nodes{read, acquire, save, first, second, drop(b, 8)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if verifyReplacement(src, src.Lhs, src.Rhs, tc.body, nil, nil) == "" {
				t.Fatal("accepted invalid replacement")
			}
		})
	}

	t.Run("failed acquisition", func(t *testing.T) {
		next := ir.NewCallExpr(pos, ir.OCALLFUNC, fresh.Nname, nil)
		next.SetType(ptr)
		src := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{p, q}, ir.Nodes{call, next})
		p.Defn, q.Defn = src, src
		defer func() { p.Defn, q.Defn = nil, nil }()
		verify := func(dst ir.Node, rollback ir.Nodes) string {
			test := ir.NewBinaryExpr(pos, ir.OEQ, dst, ir.NewNilExpr(pos, ptr))
			guard := ir.NewIfStmt(pos, test, append(rollback, ir.NewReturnStmt(pos, nil)), nil)
			check := ir.NewBlockStmt(pos, ir.Nodes{set(b, next), guard})
			body := ir.Nodes{set(a, call), check, set(p, a), set(q, b)}
			return verifyReplacement(src, src.Lhs, src.Rhs, body, nil, nil)
		}
		if msg := verify(b, ir.Nodes{drop(a, 8)}); msg != "" {
			t.Fatal(msg)
		}
		for _, tc := range []struct {
			name string
			dst  ir.Node
			body ir.Nodes
		}{
			{"missing", b, nil},
			{"wrong guard", a, ir.Nodes{drop(a, 8)}},
			{"wrong size", b, ir.Nodes{drop(a, 16)}},
			{"failed result", b, ir.Nodes{drop(b, 8)}},
			{"release twice", b, ir.Nodes{drop(a, 8), drop(a, 8)}},
			{"read after rollback", b, ir.Nodes{drop(a, 8), set(p, a)}},
		} {
			if verify(tc.dst, tc.body) == "" {
				t.Errorf("accepted %s", tc.name)
			}
		}
	})

	t.Run("promoted new", func(t *testing.T) {
		newValue := ir.NewUnaryExpr(pos, ir.ONEW, nil)
		newValue.SetType(ptr)
		alloc := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipAlloc"), types.NewSignature(nil,
			[]*types.Field{field(types.Types[types.TUINTPTR])}, []*types.Field{field(ptr)}))
		size := ir.NewUintptr(pos, 8)
		v := ir.NewCallExpr(pos, ir.OCALLFUNC, alloc.Nname, ir.Nodes{size})
		v.SetType(ptr)
		if !replacementOperand(v, newValue) {
			t.Fatal("rejected valid new allocation")
		}
		v.Args[0] = ir.NewUintptr(pos, 16)
		if replacementOperand(v, newValue) || replacementOperand(call, newValue) || replacementOperand(q, newValue) {
			t.Fatal("accepted a changed allocation")
		}
	})

	// p = q must also clear q's independent cleanup slot.
	move := ir.NewAssignStmt(pos, p, q)
	clear := set(q, ir.NewNilExpr(pos, ptr))
	if msg := verifyReplacement(move, ir.Nodes{p}, ir.Nodes{q}, ir.Nodes{read, clear, save, first, release}, nil, nil); msg != "" {
		t.Fatal(msg)
	}
	if verifyReplacement(move, ir.Nodes{p}, ir.Nodes{q}, ir.Nodes{read, save, first, release}, nil, nil) == "" {
		t.Fatal("accepted move without source clear")
	}
}
