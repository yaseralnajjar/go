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
	verifyReplacement := unwindPlan(nil).verifyReplacement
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

	// A plain copy cannot establish a guarded cleanup obligation.
	store := ir.NewAssignStmt(pos, p, call)
	keep := ir.Nodes{set(a, call), set(old, p), set(p, a)}
	t.Run("retention guard", func(t *testing.T) {
		slot := name("slot", true)
		active := ir.NewNameAt(pos, pkg.Lookup("active"), types.Types[types.TBOOL])
		active.Class = ir.PAUTO
		active.SetAutoTemp(true)
		good := func() *ir.IfStmt {
			return ir.NewIfStmt(pos, active, ir.Nodes{set(slot, old), set(active, ir.NewBool(pos, false))}, ir.Nodes{drop(old, 8)})
		}
		verify := func(suffix ...ir.Node) string {
			plan := map[*ir.Name]retainedOwner{p: {slot: slot, active: active}}
			return verifyReplacement(store, ir.Nodes{p}, ir.Nodes{call}, append(keep, suffix...), plan, nil)
		}
		if msg := verify(good()); msg != "" {
			t.Fatal(msg)
		}
		// A move on one predecessor makes the old generation
		// optional. Its inactive release needs the same nil guard
		// as an ordinary conditional replacement.
		optional := func(g *ir.IfStmt) string {
			plan := map[*ir.Name]retainedOwner{p: {slot: slot, active: active}}
			return verifyReplacement(store, ir.Nodes{p}, ir.Nodes{call}, append(keep, g), plan, map[ir.Node]bool{p: true})
		}
		if optional(good()) == "" {
			t.Fatal("unguarded release of possibly empty owner")
		}
		g := good()
		test := ir.NewBinaryExpr(pos, ir.ONE, old, ir.NewNilExpr(pos, ptr))
		g.Else = ir.Nodes{ir.NewIfStmt(pos, test, g.Else, nil)}
		if msg := optional(g); msg != "" {
			t.Fatal(msg)
		}
		test.X = a
		if optional(g) == "" {
			t.Fatal("guard on the wrong generation")
		}
		if verify() == "" || verify(good(), good()) == "" || verify(drop(old, 8)) == "" {
			t.Fatal("missing or duplicate guard accepted")
		}
		for i, mutate := range []func(*ir.IfStmt){
			func(g *ir.IfStmt) { g.Cond = ir.NewBool(pos, true) },
			func(g *ir.IfStmt) { g.Cond = old },
			func(g *ir.IfStmt) { g.Body[0] = set(a, old) },
			func(g *ir.IfStmt) { g.Body[0] = set(slot, a) },
			func(g *ir.IfStmt) { g.Body[1] = set(active, ir.NewBool(pos, true)) },
			func(g *ir.IfStmt) { g.Body = g.Body[:1] },
			func(g *ir.IfStmt) { g.Else = nil },
			func(g *ir.IfStmt) { g.Else[0] = drop(slot, 8) },
			func(g *ir.IfStmt) { g.Else[0] = drop(old, 4) },
			func(g *ir.IfStmt) { g.Else[0] = drop(a, 8) },
			func(g *ir.IfStmt) { g.Else[0].(*ir.CallExpr).GoDefer = true },
			func(g *ir.IfStmt) { g.Else[0].(*ir.CallExpr).KeepAlive = []*ir.Name{a} },
			func(g *ir.IfStmt) { g.Else[0].(*ir.CallExpr).RType = drop(old, 8) },
			func(g *ir.IfStmt) { g.Else[0].(*ir.CallExpr).DeferAt = drop(old, 8) },
			func(g *ir.IfStmt) { g.SetInit(ir.Nodes{drop(old, 8)}) },
			func(g *ir.IfStmt) { g.Else = append(g.Else, drop(old, 8)) },
		} {
			g := good()
			mutate(g)
			if verify(g) == "" {
				t.Errorf("accepted corrupt guard %d", i)
			}
		}
	})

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

	t.Run("fallible scalar", func(t *testing.T) {
		word, flag := types.Types[types.TINT64], types.Types[types.TBOOL]
		x, v, failed := name("x", false), name("value", true), name("failed", true)
		x.SetType(word)
		v.SetType(word)
		failed.SetType(flag)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("scalar"), types.NewSignature(nil, nil, []*types.Field{field(word), field(flag)}))
		get := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		get.SetType(fn.Type().ResultsTuple())
		signals := unwindPlan{fn: get}
		src := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{p, x}, ir.Nodes{call, get})
		p.Defn = src
		defer func() { p.Defn = nil }()
		as := ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{v, failed}, ir.Nodes{get})
		check := func(test, result ir.Node, rollback ...ir.Node) string {
			failure := ir.NewIfStmt(pos, test, append(rollback, ir.NewReturnStmt(pos, nil)), nil)
			checked := ir.NewBlockStmt(pos, ir.Nodes{as, failure})
			body := ir.Nodes{set(a, call), checked, set(p, a), set(x, result)}
			return signals.verifyReplacement(src, src.Lhs, src.Rhs, body, nil, nil)
		}
		if msg := check(failed, v, drop(a, 8)); msg != "" {
			t.Fatal(msg)
		}
		if check(failed, v) == "" || check(v, v, drop(a, 8)) == "" || check(failed, x, drop(a, 8)) == "" ||
			check(failed, v, drop(b, 8)) == "" || check(failed, v, drop(a, 8), drop(a, 8)) == "" {
			t.Fatal("accepted changed scalar result, guard or rollback")
		}
	})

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

// Build an assignment whose final scalar call can fail. The reference
// model pushes only freshly acquired owners onto a stack. A borrowed
// name retains its original obligation until commit. The failure path
// must pop exactly this stack, with no omission or duplication.
func FuzzReplacementRollback(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word, flag := types.Types[types.TINT64], types.Types[types.TBOOL]
	ptr := types.NewPtr(word)
	pkg := types.NewPkg("rollback.test", "rollback")
	field := func(t *types.Type) *types.Field { return types.NewField(pos, nil, t) }
	fresh := ir.NewFunc(pos, pos, pkg.Lookup("make"), types.NewSignature(nil, nil, []*types.Field{field(ptr)}))
	scalarFn := ir.NewFunc(pos, pos, pkg.Lookup("get"), types.NewSignature(nil, nil, []*types.Field{field(word), field(flag)}))
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{field(ptr), field(types.Types[types.TUINTPTR])}, nil))
	f.Add([]byte{1, 0, 2, 1}, []byte{3, 0})
	f.Add([]byte{1, 1}, []byte{0, 1})
	f.Add([]byte{2, 0}, []byte{0})
	f.Add([]byte{1}, []byte{0, 0})
	f.Add([]byte{0}, []byte{})
	f.Fuzz(func(t *testing.T, inputs, releases []byte) {
		if len(inputs) == 0 || len(inputs) > 16 || len(releases) > 17 {
			return
		}
		var lhs, rhs, body, temps, clearInputs, stores ir.Nodes
		var stack []int
		var id int
		name := func(typ *types.Type, temp bool) *ir.Name {
			id++
			n := ir.NewNameAt(pos, pkg.LookupNum("var", id), typ)
			n.Class = ir.PAUTO
			n.SetAutoTemp(temp)
			return n
		}
		for i, b := range inputs {
			var v ir.Node
			switch b % 3 {
			case 0:
				v = ir.NewUintptr(pos, int64(i))
			case 1:
				v = ir.NewCallExpr(pos, ir.OCALLFUNC, fresh.Nname, nil)
				v.SetType(ptr)
				stack = append(stack, i)
			case 2:
				v = name(ptr, false)
				clearInputs = append(clearInputs, ir.NewAssignStmt(pos, v, ir.NewNilExpr(pos, ptr)))
			}
			x, tmp := name(v.Type(), false), name(v.Type(), true)
			lhs, rhs = append(lhs, x), append(rhs, v)
			body = append(body, ir.NewAssignStmt(pos, tmp, v))
			temps = append(temps, tmp)
			stores = append(stores, ir.NewAssignStmt(pos, x, tmp))
		}
		get := ir.NewCallExpr(pos, ir.OCALLFUNC, scalarFn.Nname, nil)
		get.SetType(scalarFn.Type().ResultsTuple())
		x, v, failed := name(word, false), name(word, true), name(flag, true)
		lhs, rhs = append(lhs, x), append(rhs, get)
		source := ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		for _, dst := range lhs {
			dst.(*ir.Name).Defn = source
		}
		as := ir.NewAssignListStmt(pos, ir.OAS2FUNC, ir.Nodes{v, failed}, ir.Nodes{get})
		var rollback ir.Nodes
		valid := true
		for _, b := range releases {
			i := int(b) % len(temps)
			if len(stack) == 0 || stack[len(stack)-1] != i {
				valid = false
			} else {
				stack = stack[:len(stack)-1]
			}
			rollback = append(rollback, ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{temps[i], ir.NewUintptr(pos, 8)}))
		}
		guard := ir.NewIfStmt(pos, failed, append(rollback, ir.NewReturnStmt(pos, nil)), nil)
		body = append(body, ir.NewBlockStmt(pos, ir.Nodes{as, guard}))
		body = append(body, clearInputs...)
		body = append(body, stores...)
		body = append(body, ir.NewAssignStmt(pos, x, v))
		signals := unwindPlan{scalarFn: get}
		problem := signals.verifyReplacement(source, lhs, rhs, body, nil, nil)
		if (problem == "") != (valid && len(stack) == 0) {
			t.Fatalf("inputs %v, releases %v, remaining %v, verifier %q", inputs, releases, stack, problem)
		}
	})
}

// Every incoming owner has a pending reader. A valid list of guards
// is any permutation of the owners, each paired with its own slot,
// its incoming generation and a release of that same generation.
func FuzzReplacementRetention(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	ptr := types.NewPtr(types.Types[types.TINT64])
	pkg := types.NewPkg("retention.test", "retention")
	field := func(t *types.Type) *types.Field { return types.NewField(pos, nil, t) }
	fresh := ir.NewFunc(pos, pos, pkg.Lookup("make"), types.NewSignature(nil, nil, []*types.Field{field(ptr)}))
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{field(ptr), field(types.Types[types.TUINTPTR])}, nil))
	f.Add(uint8(0), []byte{0, 0, 0})
	f.Add(uint8(1), []byte{1, 1, 1, 0, 0, 0})
	f.Add(uint8(1), []byte{0, 0, 0, 0, 0, 0})
	f.Add(uint8(1), []byte{0, 0, 1, 1, 1, 0})
	f.Add(uint8(1), []byte{0, 1, 1, 1, 0, 0})
	f.Add(uint8(3), []byte{})
	f.Fuzz(func(t *testing.T, width uint8, order []byte) {
		n := int(width%8) + 1
		if len(order) > 27 || len(order)%3 != 0 {
			return
		}
		var lhs, rhs, body, stores, slots, old, flags ir.Nodes
		keep := make(map[*ir.Name]retainedOwner)
		for i := range n {
			name := func(prefix string) *ir.Name {
				x := ir.NewNameAt(pos, pkg.LookupNum(prefix, i), ptr)
				x.Class = ir.PAUTO
				x.SetAutoTemp(prefix != "p")
				return x
			}
			p, slot, in, out := name("p"), name("slot"), name("in"), name("out")
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fresh.Nname, nil)
			call.SetType(ptr)
			lhs.Append(p)
			rhs.Append(call)
			body.Append(ir.NewAssignStmt(pos, in, call))
			stores.Append(ir.NewAssignStmt(pos, out, p), ir.NewAssignStmt(pos, p, in))
			active := ir.NewNameAt(pos, pkg.LookupNum("active", i), types.Types[types.TBOOL])
			active.Class = ir.PAUTO
			active.SetAutoTemp(true)
			flags.Append(active)
			keep[p] = retainedOwner{slot: slot, active: active}
			old.Append(out)
			slots.Append(slot)
		}
		body.Append(stores...)
		seen := make([]bool, n)
		valid := len(order) == 3*n
		for i := 0; i < len(order); i += 3 {
			a, b, c := int(order[i])%n, int(order[i+1])%n, int(order[i+2])%n
			if a != b || b != c || seen[a] {
				valid = false
			}
			seen[a] = true
			clear := ir.NewAssignStmt(pos, flags[a], ir.NewBool(pos, false))
			save := ir.NewAssignStmt(pos, slots[a], old[b])
			drop := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{old[c], ir.NewUintptr(pos, 8)})
			body.Append(ir.NewIfStmt(pos, flags[a], ir.Nodes{save, clear}, ir.Nodes{drop}))
		}
		src := ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		problem := unwindPlan(nil).verifyReplacement(src, lhs, rhs, body, keep, nil)
		if (problem == "") != valid {
			t.Fatalf("%d owners, order %v: verifier %q, valid %t", n, order, problem, valid)
		}
	})
}
