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
	t.Run("exit order", func(t *testing.T) {
		c := checker{heap: []*ir.Name{s}, growing: map[*ir.Name]*ir.Name{s: record}}
		if !c.checkCleanup(ir.Nodes{drain, backing}, frameExit(nil)) {
			t.Fatal("rejected element release before storage release")
		}
		for _, body := range []ir.Nodes{{drain}, {backing}, {backing, drain}, {wrong, backing}, {drain, drain, backing}} {
			if c.checkCleanup(body, frameExit(nil)) {
				t.Fatal("accepted invalid pointer slice cleanup")
			}
		}
	})
	t.Run("row frame", func(t *testing.T) {
		rows := local("rows", types.NewSlice(types.NewSlice(types.Types[types.TUINT8])))
		drop := call("ownershipDropRows", rows, ir.NewUintptr(pos, 1))
		size := call("ownershipDropRows", rows, ir.NewUintptr(pos, 2))
		a := fixedAudit{storage: map[*ir.Name]*ir.Name{rows: record}}
		for i, body := range []ir.Nodes{
			{drop, backing}, {drop}, {backing}, {backing, drop}, {drop, drop, backing}, {size, backing}, {drain, backing},
		} {
			a.problem = ""
			a.releases(body, []*ir.Name{rows}, 0, rows)
			if (a.problem == "") != (i == 0) {
				t.Fatalf("cleanup %d: %q", i, a.problem)
			}
		}
	})
	t.Run("retained backing", func(t *testing.T) {
		prev := local("prev", s.Type())
		c := checker{heap: []*ir.Name{prev, s}, growing: map[*ir.Name]*ir.Name{s: record, prev: record}}
		if c.checkCleanup(ir.Nodes{drain, backing}, scopeExit(1)) {
			t.Fatal("released the backing record of an outer slice")
		}
		c.heap = c.heap[1:]
		c.deferredDrops = []*ir.Name{record}
		if c.checkCleanup(ir.Nodes{drain, backing}, scopeExit(0)) {
			t.Fatal("released a deferred backing record during rollback")
		}
	})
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
	typecheck.Target = ir.NewPackage(true)
	typecheck.Target.OwnershipAppends = map[*ir.CallExpr]*ir.Name{app: record}
	t.Run("row obligations", func(t *testing.T) {
		saved := fn.Body
		defer func() { fn.Body = saved }()
		row := types.NewSlice(types.Types[types.TUINT16])
		rows := local("rows", types.NewSlice(row))
		birth := ir.NewAssignStmt(pos, rows, nil)
		input := local("input", row)
		clone := call("ownershipCloneSlice", input, ir.NewUintptr(pos, 2), ir.NewBool(pos, true))
		clone.SetType(row)
		app := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{rows, clone})
		app.SetType(rows.Type())
		typecheck.Target.OwnershipAppends[app] = record
		push := ir.NewAssignStmt(pos, rows, app)
		drain := call("ownershipDropRows", rows, ir.NewUintptr(pos, 2))
		item := ir.NewIndexExpr(pos, rows, index)
		item.SetType(row)
		size := ir.NewAssignStmt(pos, local("n", index.Type()), ir.NewUnaryExpr(pos, ir.OLEN, item))
		check := func(want bool, body ...ir.Node) {
			t.Helper()
			fn.Body = append(ir.Nodes{birth, seed, push}, body...)
			problem := verifyHeaderSlices(fn, map[*ir.Name]*ir.Name{rows: record}, nil, nil)
			if (problem == "") != want {
				t.Fatalf("row audit accepted = %v, want %v (%s)", problem == "", want, problem)
			}
		}
		shutdown := func(want bool, drops ...ir.Node) {
			t.Helper()
			guard := ir.NewIfStmt(pos, ir.NewBool(pos, true), append(ir.Nodes(drops), ret), nil)
			if frameShutdown(guard) != want {
				t.Fatalf("cancellation cleanup accepted = %v, want %v", !want, want)
			}
		}
		shutdown(true, drain, backing)
		shutdown(false, drain)
		shutdown(false, backing, drain)
		shutdown(false, drain, drain, backing)
		shutdown(false, drain, size, backing)
		shutdown(false, call("ownershipDropRows", rows, ir.NewUintptr(pos, 1)), backing)
		check(true, size, drain, backing)
		check(false, backing)
		check(false, drain, drain, backing)
		check(false, backing, drain)
		check(false, drain, backing, size)
		check(false, call("ownershipDropRows", rows, ir.NewUintptr(pos, 1)), backing)
		check(false, call("ownershipDropPointers", rows, ir.NewUintptr(pos, 2)), backing)
		check(false, ir.NewAssignStmt(pos, input, item), drain, backing)
		check(false, ir.NewAssignStmt(pos, item, input), drain, backing)
		clone.Args[1] = ir.NewUintptr(pos, 1)
		check(false, drain, backing)
		clone.Args[1] = ir.NewUintptr(pos, 2)
		app.Args[1] = input
		check(false, drain, backing)
		app.Args[1] = clone
		delete(typecheck.Target.OwnershipAppends, app)
		check(false, drain, backing)
	})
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
	take := func(name string, src ir.Node) *ir.AssignStmt {
		dst := local(name, ptr)
		get := call("ownershipTakePointer", src)
		get.SetType(ptr)
		as := ir.NewAssignStmt(pos, dst, get)
		as.Def = true
		dst.Defn = as
		as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, dst)})
		return as
	}
	remove := take("removed", s)
	other := take("other", local("another", s.Type()))
	end := ir.NewBinaryExpr(pos, ir.OSUB, ir.NewUnaryExpr(pos, ir.OLEN, s), ir.NewInt(pos, 1))
	shorten := keep(end)
	unchanged := keep(ir.NewUnaryExpr(pos, ir.OLEN, s))
	unbounded := keep(end)
	unbounded.Y.(*ir.SliceExpr).SetBounded(false)
	batch := func(a, b *ir.Name) *ir.AssignStmt {
		call := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{s, a, b})
		call.SetType(s.Type())
		typecheck.Target.OwnershipAppends[call] = record
		return ir.NewAssignStmt(pos, s, call)
	}
	both := batch(p, q)
	swap := call("ownershipSwapPointers", s, index, ir.NewInt(pos, 1))
	badSwap := call("ownershipSwapPointers", s, index, ir.NewInt(pos, 2))
	for _, tc := range []struct {
		name      string
		body      ir.Nodes
		load, cut *ir.AssignStmt
		valid     bool
	}{
		{"take", ir.Nodes{birth, seed, push, clear, remove, shorten, drain, backing}, remove, shorten, true},
		{"unregistered", ir.Nodes{birth, seed, push, clear, remove, shorten, drain, backing}, nil, nil, false},
		{"missing pair", ir.Nodes{birth, seed, push, clear, drain, backing}, remove, shorten, false},
		{"wrong storage", ir.Nodes{birth, seed, push, clear, other, shorten, drain, backing}, other, shorten, false},
		{"empty take", ir.Nodes{birth, seed, remove, shorten, drain, backing}, remove, shorten, false},
		{"stale take", ir.Nodes{birth, seed, push, clear, load, remove, shorten, read, drain, backing}, remove, shorten, false},
		{"uncommitted take", ir.Nodes{birth, seed, push, clear, remove, drain, backing}, remove, shorten, false},
		{"separated take", ir.Nodes{birth, seed, push, clear, remove, reset, shorten, drain, backing}, remove, shorten, false},
		{"wrong prefix", ir.Nodes{birth, seed, push, clear, remove, unchanged, drain, backing}, remove, unchanged, false},
		{"unchecked prefix", ir.Nodes{birth, seed, push, clear, remove, unbounded, drain, backing}, remove, unbounded, false},
		{"duplicate take", ir.Nodes{birth, seed, push, clear, remove, shorten, remove, shorten, drain, backing}, remove, shorten, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			var takes pointerTakes
			if tc.load != nil {
				takes = pointerTakes{tc.load: tc.cut}
			}
			problem := verifyHeaderSlices(fn, map[*ir.Name]*ir.Name{s: record}, takes, nil)
			if (problem == "") != tc.valid {
				t.Fatalf("valid=%v, diagnostic %q", tc.valid, problem)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"swap", ir.Nodes{birth, seed, both, clear, reset, swap, drain, backing}, true},
		{"swap live borrow", ir.Nodes{birth, seed, both, clear, reset, load, swap, read, drain, backing}, false},
		{"swap past end", ir.Nodes{birth, seed, both, clear, reset, badSwap, drain, backing}, false},
		{"swap after cut", ir.Nodes{birth, seed, both, clear, reset, one, drop, keep(cut), swap, drain, backing}, false},
		{"swap uninitialized", ir.Nodes{birth, seed, swap, drain, backing}, false},
		{"batch", ir.Nodes{birth, seed, both, clear, reset, two, drop, keep(cut), drain, backing}, true},
		{"batch duplicate", ir.Nodes{birth, seed, batch(p, p), clear, clear, drain, backing}, false},
		{"batch temporary", ir.Nodes{birth, seed, batch(temp, q), finish, reset, drain, backing}, false},
		{"batch missing clear", ir.Nodes{birth, seed, both, clear, drain, backing}, false},
		{"batch reversed", ir.Nodes{birth, seed, both, reset, clear, drain, backing}, false},
		{"batch branch", ir.Nodes{birth, seed, both, clear, exit, reset, drain, backing}, false},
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
			problem := verifyHeaderSlices(fn, map[*ir.Name]*ir.Name{s: record}, nil, nil)
			if (problem == "") != tc.valid {
				t.Fatalf("valid=%v, diagnostic %q", tc.valid, problem)
			}
		})
	}
	list := local("list", types.NewSlice(types.Types[types.TSTRING]))
	zero := ir.NewAssignStmt(pos, list, nil)
	arg := local("word", types.Types[types.TSTRING])
	appendToList := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{list, arg})
	appendToList.SetType(list.Type())
	typecheck.Target.OwnershipAppends[appendToList] = record
	extend := ir.NewAssignStmt(pos, list, appendToList)
	otherList := local("words", list.Type())
	borrow := ir.NewAssignStmt(pos, list, otherList)
	unchecked := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{list, arg})
	unchecked.SetType(list.Type())
	untracked := ir.NewAssignStmt(pos, list, unchecked)
	branch := ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{backing}, nil)
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"list growth", ir.Nodes{zero, seed, extend, extend, backing}, true},
		{"list unstored", ir.Nodes{zero, extend, backing}, false},
		{"list untracked", ir.Nodes{zero, seed, untracked, backing}, false},
		{"list borrowed", ir.Nodes{zero, seed, borrow, extend, backing}, false},
		{"list early", ir.Nodes{zero, seed, backing, extend}, false},
		{"list duplicate", ir.Nodes{zero, seed, backing, backing}, false},
		{"list leak", ir.Nodes{zero, seed, extend, exit, backing}, false},
		{"list conditional", ir.Nodes{zero, seed, branch, extend, backing}, false},
		{"list wrong drop", ir.Nodes{zero, seed, drain, backing}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			problem := verifyHeaderSlices(fn, map[*ir.Name]*ir.Name{list: record}, nil, nil)
			if (problem == "") != tc.valid {
				t.Fatalf("valid=%v, diagnostic %q", tc.valid, problem)
			}
		})
	}

	buf := local("buf", types.NewSlice(types.Types[types.TUINT8]))
	bufDecl := ir.NewAssignStmt(pos, buf, nil)
	mixed := ir.NewAssignStmt(pos, buf, nil)
	mixed.SetInit(ir.Nodes{seed})
	growth := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{buf, ir.NewInt(pos, 1)})
	growth.SetType(buf.Type())
	typecheck.Target.OwnershipAppends[growth] = record
	grow := ir.NewAssignStmt(pos, buf, growth)
	replace := ir.NewAssignStmt(pos, buf, local("otherBuf", buf.Type()))
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"local", ir.Nodes{bufDecl, seed, grow, backing}, true},
		{"local mixed", ir.Nodes{mixed, grow, backing}, true},
		{"local lost record", ir.Nodes{bufDecl, grow, backing}, false},
		{"local repeated", ir.Nodes{mixed, grow, mixed, backing}, false},
		{"local replaced", ir.Nodes{mixed, replace, backing}, false},
		{"local expired", ir.Nodes{mixed, backing, grow}, false},
		{"local duplicate", ir.Nodes{mixed, backing, backing}, false},
		{"local leaked", ir.Nodes{mixed, grow, exit, backing}, false},
		{"local conditional", ir.Nodes{mixed, branch, grow, backing}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			problem := verifyHeaderSlices(fn, map[*ir.Name]*ir.Name{buf: record}, nil, map[ir.Node]*ir.Name{backing: buf})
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
	swap := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSwapPointers"), types.NewSignature(nil, nil, nil))
	f.Add([]byte{192, 155, 17})
	f.Add([]byte{64, 147})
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
				// Each set bit is one reachable length. Keep every
				// alternative representable when appending a batch.
				width := 1 + int(op>>6)
				if lengths>>(64-width) != 0 {
					break
				}
				args := ir.Nodes{s}
				for range width {
					args = append(args, ir.NewNilExpr(pos, s.Type().Elem()))
				}
				app := ir.NewCallExpr(pos, ir.OAPPEND, nil, args)
				flow.stmt[p] = ir.NewAssignStmt(pos, s, app)
				lengths <<= width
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
				if op&128 != 0 {
					j := int64(op >> 5 & 3)
					flow.stmt[p] = ir.NewCallExpr(pos, ir.OCALLFUNC, swap.Nname, ir.Nodes{s, ir.NewInt(pos, k), ir.NewInt(pos, j)})
					if lengths&((1<<(max(k, j)+1))-1) != 0 {
						valid = false
					}
				} else {
					flow.stmt[p] = ir.NewAssignStmt(pos, s, nil)
					lengths = 1
				}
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
	swap := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSwapPointers"), sig)
	f.Add([]byte{44, 9, 2}) // slots {0,1}, replace 2
	f.Add([]byte{44, 5, 2}) // slots {0,1}, replace 1
	f.Add([]byte{4, 161, 2})
	f.Add([]byte{8, 161, 2})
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
				if op&32 != 0 {
					m := ir.NewBinaryExpr(pos, ir.OAND, i, ir.NewInt(pos, 1))
					m.SetType(i.Type())
					index, mask = m, 6
				}
			}
			before := live
			switch op & 3 {
			case 0:
				flow.stmt[p] = ir.NewAssignStmt(pos, q, ir.NewIndexExpr(pos, s, index))
				live = mask
			case 1:
				if op&128 != 0 && k != 3 {
					j := (op >> 5) % 3
					flow.stmt[p] = ir.NewCallExpr(pos, ir.OCALLFUNC, swap.Nname, ir.Nodes{s, index, ir.NewInt(pos, int64(j))})
					mask |= 2 << j
				} else {
					flow.stmt[p] = ir.NewCallExpr(pos, ir.OCALLFUNC, replace.Nname, ir.Nodes{s, index, nil, nil})
				}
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

// FuzzGuardedPops checks a loop that can enter with any length.
// Enumerate concrete paths starting at every length up to 15. Larger
// inputs cannot be more restrictive: each step adds a constant,
// subtracts a constant or resets the length to zero. Every backedge
// tests the guard again before another pop.
func FuzzGuardedPops(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("pointer.pop.fuzz", "fuzz")
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(types.NewPtr(types.Types[types.TINT])))
	f.Add(byte(1), []byte{1})
	f.Add(byte(1), []byte{1, 1})
	f.Add(byte(0x82), []byte{4, 3, 1})
	f.Fuzz(func(t *testing.T, guard byte, ops []byte) {
		g := newForwardGraph()
		loop, exit := new(flowPoint), new(flowPoint)
		body := new(flowPoint)
		length := ir.NewUnaryExpr(pos, ir.OLEN, s)
		minimum := int(guard & 15)
		op, n := ir.OGE, minimum
		if guard&128 != 0 && minimum > 0 {
			op, n = ir.OGT, minimum-1
		}
		test := ir.NewBinaryExpr(pos, op, length, ir.NewInt(pos, int64(n)))
		var list ir.Nodes
		cuts := make(map[*flowPoint]ir.Node)
		current := body
		lengths := uint64(0xffff) & (uint64(0xffff) << minimum)
		valid := true
		for _, step := range ops[:min(40, len(ops))] {
			p, join := new(flowPoint), new(flowPoint)
			g.edge(current, p)
			g.edge(p, join)
			before := lengths
			var rhs ir.Node
			if step&3 == 0 {
				rhs = ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{s, ir.NewNilExpr(pos, s.Type().Elem())})
				lengths <<= 1
			} else {
				k := step & 3
				if k == 3 {
					cuts[p] = ir.NewInt(pos, 0)
					lengths = 1
				} else {
					cuts[p] = ir.NewBinaryExpr(pos, ir.OSUB, length, ir.NewInt(pos, int64(k)))
					if lengths&((1<<k)-1) != 0 {
						valid = false
					}
					lengths >>= k
				}
				rhs = ir.NewSliceExpr(pos, ir.OSLICE, s, nil, cuts[p], nil)
			}
			as := ir.NewAssignStmt(pos, s, rhs)
			list = append(list, as)
			g.forward.stmt[p] = as
			if step&4 != 0 {
				g.edge(current, join)
				lengths |= before
			}
			if step&8 != 0 {
				g.edge(join, loop)
			}
			current = join
		}
		g.edge(current, loop)
		g.condition(loop, test, body, exit)
		g.forward.stmt[loop] = ir.NewForStmt(pos, nil, test, nil, list, false)
		if got := validPointerCuts(g.forward, loop, s, cuts); got != valid {
			t.Fatalf("minimum %d, ops %x: validPointerCuts=%t, want %t", minimum, ops, got, valid)
		}
	})
}
