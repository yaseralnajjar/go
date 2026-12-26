// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"fmt"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Give the verifier lowered control flow directly, without invoking
// source lifetime inference. Each path after invalidation must either
// leave the scope or bind a fresh view before the next use.
func TestFrameViewAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("frame.views", "views")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
	slice := types.NewSlice(types.Types[types.TUINT8])
	local := func(name string) *ir.Name {
		v := ir.NewNameAt(pos, pkg.Lookup(name), slice)
		v.Class, v.Curfn = ir.PAUTO, fn
		return v
	}
	s, v := local("s"), local("v")
	bind := ir.NewAssignStmt(pos, v, s)
	bind.Def = true
	v.Defn = bind
	read := ir.NewUnaryExpr(pos, ir.OCLEAR, v)
	grow := ir.NewAssignStmt(pos, s, ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{s, ir.NewInt(pos, 1)}))
	cond := ir.NewBool(pos, true)
	early := ir.NewReturnStmt(pos, nil)
	loop := func(body ...ir.Node) ir.Node { return ir.NewForStmt(pos, nil, cond, nil, body, false) }
	arm := func(body ...ir.Node) ir.Node { return ir.NewIfStmt(pos, cond, body, nil) }
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{
		types.NewField(pos, nil, types.NewPtr(slice.Elem())), types.NewField(pos, nil, types.Types[types.TUINTPTR]),
	}, nil))
	addr := ir.NewUnaryExpr(pos, ir.OSPTR, s)
	addr.SetType(types.NewPtr(slice.Elem()))
	drop := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{addr, ir.NewUintptr(pos, 256)})
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"before growth", ir.Nodes{bind, read, grow}, true},
		{"after growth", ir.Nodes{bind, grow, read}, false},
		{"one path grows", ir.Nodes{bind, arm(grow), read}, false},
		{"growing path returns", ir.Nodes{bind, arm(grow, early), read}, true},
		{"growth backedge", ir.Nodes{bind, loop(read, grow)}, false},
		{"rebind each iteration", ir.Nodes{loop(bind, read, grow)}, true},
		{"bypass declaration", ir.Nodes{arm(bind), read}, false},
		{"before release", ir.Nodes{bind, read, drop}, true},
		{"after release", ir.Nodes{bind, drop, read}, false},
		{"before binding", ir.Nodes{read, bind}, false},
		{"implicit range use", ir.Nodes{bind, ir.NewRangeStmt(pos, nil, ir.NewNameAt(pos, pkg.Lookup("element"), slice.Elem()), v, ir.Nodes{grow}, false)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			a := fixedAudit{
				owners:     map[*ir.Name]frameOwner{s: {def: ir.NewAssignStmt(pos, s, nil), bytes: 256}},
				statements: map[ir.Node]ir.Node{bind: fn},
			}
			a.findViews(fn)
			a.verifyViews(fn)
			if len(a.views) != 1 || (a.problem == "") != tc.valid {
				t.Fatalf("unexpected verdict: %q", a.problem)
			}
		})
	}
	// A lookup may hide the index, but it cannot hide the generation.
	// Feed the verifier lowered paths independently of source inference.
	t.Run("returned element", func(t *testing.T) {
		old := typecheck.Target
		typecheck.Target = ir.NewPackage(true)
		defer func() { typecheck.Target = old }()
		ptr := types.NewPtr(slice.Elem())
		lookup := ir.NewFunc(pos, pos, pkg.Lookup("Lookup"), types.NewSignature(nil,
			[]*types.Field{types.NewField(pos, nil, slice)}, []*types.Field{types.NewField(pos, nil, ptr)}))
		saveSummary(typecheck.Target, lookup, ir.OwnershipSummary{Result: elementResult})
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, lookup.Nname, ir.Nodes{s})
		call.SetType(ptr)
		p := ir.NewNameAt(pos, pkg.Lookup("p"), ptr)
		p.Class, p.Curfn = ir.PAUTO, fn
		assign := ir.NewAssignStmt(pos, p, call)
		assign.Def, p.Defn = true, assign
		use := ir.NewStarExpr(pos, p)
		use.SetType(slice.Elem())
		for _, tc := range []struct {
			name  string
			body  ir.Nodes
			valid bool
		}{
			{"live", ir.Nodes{assign, use, drop}, true},
			{"released", ir.Nodes{assign, drop, use}, false},
			{"replaced", ir.Nodes{assign, arm(grow), use}, false},
			{"backedge", ir.Nodes{assign, loop(use, grow)}, false},
			{"renewed", ir.Nodes{loop(assign, use, grow)}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fn.Body = tc.body
				a := fixedAudit{
					owners:     map[*ir.Name]frameOwner{s: {def: ir.NewAssignStmt(pos, s, nil), bytes: 256}},
					statements: map[ir.Node]ir.Node{assign: fn},
				}
				a.findViews(fn)
				a.verifyViews(fn)
				if a.views[p].owner != s || (a.problem == "") != tc.valid {
					t.Fatalf("unexpected element verdict: %q", a.problem)
				}
			})
		}
	})
	// Re-entering a tuple declaration creates a new backing generation.
	// A borrowed header from an earlier iteration cannot follow it.
	other := local("other")
	pair := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{other, s}, ir.Nodes{ir.NewNilExpr(pos, slice), ir.NewNilExpr(pos, slice)})
	pair.Def, s.Defn, other.Defn = true, pair, pair
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"tuple backedge", ir.Nodes{loop(pair, bind, read, drop)}, true},
		{"previous generation", ir.Nodes{loop(pair, arm(bind), read, drop)}, false},
		{"tuple after release", ir.Nodes{loop(pair, bind, drop, read)}, false},
		{"tuple after growth", ir.Nodes{loop(pair, bind, grow, read)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			a := fixedAudit{owners: map[*ir.Name]frameOwner{s: {def: pair, bytes: 256}}, statements: map[ir.Node]ir.Node{bind: fn}}
			a.findViews(fn)
			a.verifyViews(fn)
			if len(a.views) != 1 || (a.problem == "") != tc.valid {
				t.Fatalf("unexpected tuple verdict: %q", a.problem)
			}
		})
	}
	s.Defn = nil
	// A reader carries a borrowed header inside a stack record. Give
	// the audit a fresh binding and no information from source inference.
	record := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("reader")))
	field := types.NewField(pos, pkg.Lookup("data"), slice)
	record.SetUnderlying(types.NewStruct([]*types.Field{field}))
	types.CalcSize(record)
	r := ir.NewNameAt(pos, pkg.Lookup("r"), record.PtrTo())
	r.Class, r.Curfn = ir.PAUTO, fn
	k := ir.NewStructKeyExpr(pos, field, s)
	lit := ir.NewCompLitExpr(pos, ir.OSTRUCTLIT, record, ir.Nodes{k})
	lit.SetTypecheck(1)
	ptr := ir.NewAddrExpr(pos, lit)
	ptr.SetType(r.Type())
	start := ir.NewAssignStmt(pos, r, ptr)
	start.Def, r.Defn = true, start
	inspect := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{r})
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"reader before drop", ir.Nodes{start, inspect, drop}, true},
		{"reader after drop", ir.Nodes{start, drop, inspect}, false},
		{"reader after growth", ir.Nodes{start, grow, inspect}, false},
		{"reader branch", ir.Nodes{start, arm(drop), inspect}, false},
		{"reader branch exits", ir.Nodes{start, arm(drop, early), inspect}, true},
		{"reader backedge", ir.Nodes{start, loop(inspect, drop)}, false},
		{"reader late binding", ir.Nodes{drop, start, inspect}, false},
		{"reader bypass", ir.Nodes{arm(start), inspect}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			a := fixedAudit{owners: map[*ir.Name]frameOwner{s: {def: ir.NewAssignStmt(pos, s, nil), bytes: 256}}, statements: map[ir.Node]ir.Node{start: fn}}
			a.findViews(fn)
			a.verifyViews(fn)
			if a.views[r] != (viewBinding{s, r, s}) || !a.viewSource(s, k) || (a.problem == "") != tc.valid {
				t.Fatalf("reader audit: %q", a.problem)
			}
		})
	}

	w := local("w")
	sub := ir.NewAssignStmt(pos, w, v)
	sub.Def = true
	w.Defn = sub
	use := ir.NewUnaryExpr(pos, ir.OCLEAR, w)
	for _, tc := range []struct {
		name         string
		body         ir.Nodes
		stack, valid bool
	}{
		{"derived before growth", ir.Nodes{bind, sub, use, grow}, false, true},
		{"derived after growth", ir.Nodes{bind, sub, grow, use}, false, false},
		{"derived after drop", ir.Nodes{bind, sub, drop, use}, false, false},
		{"bind after drop", ir.Nodes{drop, bind, sub, use}, false, false},
		{"derive after growth", ir.Nodes{bind, grow, sub, use}, false, false},
		{"derive on one edge", ir.Nodes{bind, arm(sub), use}, false, false},
		{"growth exits", ir.Nodes{bind, sub, arm(grow, early), use}, false, true},
		{"repeat from stack", ir.Nodes{bind, grow, sub, loop(grow, use)}, true, true},
		{"acquire on one edge", ir.Nodes{arm(grow), bind, sub, grow, use}, true, false},
		{"derived backedge", ir.Nodes{loop(bind, sub, grow, use)}, true, false},
		{"last use", ir.Nodes{loop(bind, sub, use, grow)}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			a := fixedAudit{statements: map[ir.Node]ir.Node{bind: fn, sub: fn}}
			if tc.stack {
				a.storage = map[*ir.Name]*ir.Name{s: local("record")}
			} else {
				a.owners = map[*ir.Name]frameOwner{s: {def: ir.NewAssignStmt(pos, s, nil), bytes: 256}}
			}
			a.findViews(fn)
			a.verifyViews(fn)
			if a.views[w] != (viewBinding{v, v, s}) || (a.problem == "") != tc.valid {
				t.Fatalf("unexpected derived view verdict: %q", a.problem)
			}
		})
	}

}

// Check the audit against concrete allocation numbers. Generate arbitrary
// branches and backedges. On each chosen execution, a growth always
// replaces the current allocation. Allocation zero lives on the stack.
func FuzzViewGenerations(f *testing.F) {
	initReleaseTestTypes()
	slice := types.NewSlice(types.Types[types.TUINT8])
	// The only incoming edge to the entry is the loop backedge.
	f.Add(true, []byte{1, 1, 255, 2, 2, 255, 4, 0, 255}, uint64(0))
	f.Add(false, []byte{1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4, 4}, uint64(0))
	f.Add(true, []byte{1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4, 4}, uint64(0))
	f.Add(false, []byte{1, 1, 1, 2, 2, 2, 4, 3, 3, 3, 0, 2}, uint64(1<<3))
	f.Fuzz(func(t *testing.T, owned bool, code []byte, edges uint64) {
		n := min(len(code)/3, 64)
		if n < 2 {
			return
		}
		owner, first, last := new(ir.Name), new(ir.Name), new(ir.Name)
		owner.SetType(slice)
		first.SetType(slice)
		last.SetType(slice)
		var a fixedAudit
		if owned {
			a.owners = map[*ir.Name]frameOwner{owner: {def: new(ir.AssignStmt)}}
		}
		g := newForwardGraph()
		g.uses[first], g.uses[last] = nil, nil
		points := make([]flowPoint, n)
		const (
			reset = iota
			bind
			derive
			grow
			read
		)
		for i := range points {
			p := &points[i]
			switch code[3*i] % 5 {
			case reset:
				p.def = owner
			case bind:
				p.def = first
			case derive:
				g.access(p, flowAccess{loan: loan{root: first}})
				p.def = last
			case grow:
				p.grow = owner
			case read:
				g.access(p, flowAccess{loan: loan{root: last}})
			}
			for _, j := range code[3*i+1 : 3*i+3] {
				if int(j) < n {
					g.edge(p, &points[j])
				}
			}
		}
		if !a.validViewFlow(g.forward, &points[0], first, viewBinding{owner, first, owner}) ||
			!a.validViewFlow(g.forward, &points[0], last, viewBinding{first, first, owner}) {
			return
		}
		start := 0
		if owned {
			start = 1
		}
		current, x, y := start, -1, -1
		check := func(i, alias int) {
			if alias != 0 && alias != current {
				t.Fatalf("point %d uses allocation %d with current allocation %d", i, alias, current)
			}
		}
		for i, k := 0, 0; i < n && k < 64; k++ {
			switch code[3*i] % 5 {
			case reset:
				current, x, y = start, -1, -1
			case bind:
				x, y = current, -1
			case derive:
				check(i, x)
				y = x
			case grow:
				current++
			case read:
				check(i, y)
			}
			i = int(code[3*i+1+int(edges>>k&1)])
		}
	})
}

// Use ordinary Go slicing as the reference for a chain of projections.
// A callee can extend a short view to its capacity. Check every reachable
// element, including the part past the visible length.
func FuzzViewIntervals(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("borrow.intervals", "intervals")
	elem := types.Types[types.TUINT64]
	typ := types.NewSlice(elem)
	root := ir.NewNameAt(pos, pkg.Lookup("root"), types.NewArray(elem, 128))
	header := ir.NewNameAt(pos, pkg.Lookup("v"), typ)
	f.Add([]byte{0, 1, 0, 2, 3, 11, 0, 1, 0})
	f.Add([]byte{7, 2, 7, 3, 2, 0, 9, 0, 1})
	f.Add([]byte{128, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		var array [128]uint64
		for i := range array {
			array[i] = uint64(i)
		}
		v := array[:]
		base := whole(root)
		for i := 0; i+2 < len(data) && i < 96; i += 3 {
			lo := int(data[i]) % (cap(v) + 1)
			hi := lo + int(data[i+1])%(cap(v)-lo+1)
			op := ir.OSLICE
			var limit ir.Node
			if b := data[i+2]; b&1 == 1 {
				end := hi + int(b>>1)%(cap(v)-hi+1)
				op, limit = ir.OSLICE3, ir.NewInt(pos, int64(end))
				v = v[lo:hi:end]
			} else {
				v = v[lo:hi]
			}
			expr := ir.NewSliceExpr(pos, op, header, ir.NewInt(pos, int64(lo)), ir.NewInt(pos, int64(hi)), limit)
			expr.SetType(typ)
			base = viewInterval(base, expr)
			if base.root != root || base.hi-base.lo != int64(cap(v))*8 {
				t.Fatalf("projection %d: range [%d,%d) for capacity %d", i/3, base.lo, base.hi, cap(v))
			}
			for j, index := range v[:cap(v)] {
				at := int64(j)
				got := whole(header).elements(at, at+1, 8).relativeTo(base)
				if got.root != root || got.lo != int64(index)*8 || got.hi != got.lo+8 {
					t.Fatalf("projection %d, element %d: [%d,%d) for original index %d", i/3, j, got.lo, got.hi, index)
				}
			}
		}
	})
}

// A local header and its record must start empty in the same declaration.
// The post-escape proof must detect a detached or substituted initializer.
func TestFrameViewZeroDeclaration(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("frame.zero", "zero")
	buf := types.NewSlice(types.Types[types.TUINT8])
	for _, change := range []string{"valid", "with declaration", "missing zero", "hidden zero", "unrelated declaration", "wrong record", "nonzero record", "record init", "definition", "address", "nonzero header"} {
		t.Run(change, func(t *testing.T) {
			x := ir.NewNameAt(pos, pkg.Lookup("x"), buf)
			x.Class = ir.PAUTO
			y := ir.NewNameAt(pos, pkg.Lookup("y"), buf)
			slot := ir.NewNameAt(pos, pkg.Lookup("slot"), types.Types[types.TUINTPTR])
			zero := ir.NewAssignStmt(pos, slot, nil)
			start := ir.NewAssignStmt(pos, x, nil)
			start.SetInit(ir.Nodes{zero})
			a := fixedAudit{storage: map[*ir.Name]*ir.Name{x: slot}, records: map[*ir.Name]*ir.AssignStmt{slot: zero}}
			switch change {
			case "with declaration":
				start.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, x), zero})
			case "missing zero":
				start.SetInit(nil)
			case "hidden zero":
				start.SetInit(ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{zero})})
			case "unrelated declaration":
				start.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, y), zero})
			case "wrong record":
				zero.X = ir.NewNameAt(pos, pkg.Lookup("other"), slot.Type())
			case "nonzero record":
				zero.Y = ir.NewUintptr(pos, 1)
			case "record init":
				zero.SetInit(ir.Nodes{ir.NewAssignStmt(pos, x, y)})
			case "definition":
				start.Def = true
			case "address":
				x.SetAddrtaken(true)
			case "nonzero header":
				start.Y = y
			}
			want := change == "valid" || change == "with declaration"
			if got := a.zeroSliceDecl(start, x); got != want {
				t.Fatalf("zero declaration = %v, want %v", got, want)
			}
		})
	}
}

// The frame audit must recover the same immediate source without
// consulting the loans inferred by the front end.
func TestConvertedViewBinding(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("frame.convert", "convert")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
	slice := types.NewSlice(types.Types[types.TUINT8])
	data := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("data")))
	data.SetUnderlying(slice)
	types.CalcSize(data)
	s := ir.NewNameAt(pos, pkg.Lookup("s"), slice)
	v := ir.NewNameAt(pos, pkg.Lookup("v"), data)
	s.Class, s.Curfn = ir.PAUTO, fn
	v.Class, v.Curfn = ir.PAUTO, fn
	other := ir.NewNameAt(pos, pkg.Lookup("other"), types.NewSlice(types.Types[types.TINT8]))
	other.Class, other.Curfn = ir.PAUTO, fn
	for _, tc := range []struct {
		name string
		edit func(*ir.ConvExpr)
	}{
		{"header", nil},
		{"different element", func(c *ir.ConvExpr) { c.X = other }},
		{"different destination", func(c *ir.ConvExpr) { c.SetType(slice) }},
		{"initializer", func(c *ir.ConvExpr) { c.SetInit(ir.Nodes{ir.NewUnaryExpr(pos, ir.OCLEAR, s)}) }},
		{"hidden operand", func(c *ir.ConvExpr) { c.ElemRType = s }},
		{"nested", func(c *ir.ConvExpr) { c.X = ir.NewConvExpr(pos, ir.OCONVNOP, slice, s) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ir.NewConvExpr(pos, ir.OCONVNOP, data, s)
			if tc.edit != nil {
				tc.edit(c)
			}
			as := ir.NewAssignStmt(pos, v, c)
			as.Def = true
			v.Defn = as
			dst, root := frameViewBinding(as)
			a := fixedAudit{views: map[*ir.Name]viewBinding{v: {s, v, s}}}
			if a.savedHeader(v, s) != (tc.edit == nil) || a.savedHeader(v, other) {
				t.Fatal("incorrect saved header verdict")
			}
			if tc.edit == nil {
				if dst != v || root != s || !directSliceView(as, v, s) {
					t.Fatal("missing converted view")
				}
			} else if dst != nil || root != nil {
				t.Fatal("invalid converted view")
			}
		})
	}
}

// Measure the lifetime walk separately from building the graph. Each
// diamond reads the same view on either path before the next join.
func BenchmarkViewFlow(b *testing.B) {
	initReleaseTestTypes()
	slice := types.NewSlice(types.Types[types.TUINT8])
	owner, v := new(ir.Name), new(ir.Name)
	owner.SetType(slice)
	v.SetType(slice)
	binding := viewBinding{owner, v, owner}
	var a fixedAudit
	for _, size := range []int{16, 128, 1024} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			g := newForwardGraph()
			g.uses[v] = nil
			entry := &flowPoint{def: v}
			prev := entry
			for range size {
				join := new(flowPoint)
				for range 2 {
					read := new(flowPoint)
					g.access(read, flowAccess{loan: whole(v)})
					g.edge(prev, read)
					g.edge(read, join)
				}
				prev = join
			}
			b.ReportAllocs()
			for b.Loop() {
				if !a.validViewFlow(g.forward, entry, v, binding) {
					b.Fatal("lost live view at a join")
				}
			}
		})
	}
}

// Compare long straight-line regions with regions that join two possible
// origins. Every use must be safe for each origin that reaches it.
func BenchmarkJoinedLoan(b *testing.B) {
	initReleaseTestTypes()
	typ := types.NewSlice(types.Types[types.TUINT8])
	x, y, z := new(ir.Name), new(ir.Name), new(ir.Name)
	for _, v := range []*ir.Name{x, y, z} {
		v.SetType(typ)
	}
	left, right := ir.NewAssignStmt(src.NoXPos, x, y), ir.NewAssignStmt(src.NoXPos, x, z)
	plan := joinedLoan{decl: left, sources: map[*ir.AssignStmt]loan{left: whole(y), right: whole(z)}}
	for _, branches := range []int{0, 1, 32} {
		b.Run(fmt.Sprint(branches), func(b *testing.B) {
			g := newForwardGraph()
			g.uses[x] = nil
			entry := new(flowPoint)
			g.forward.stmt[entry] = left
			prev := entry
			for i := range 1024 {
				next := new(flowPoint)
				if branches != 0 && i%(1024/branches) == 0 {
					replace := new(flowPoint)
					g.forward.stmt[replace] = right
					g.edge(prev, replace)
					g.edge(replace, next)
				}
				g.edge(prev, next)
				g.access(next, flowAccess{loan: whole(x), read: true})
				prev = next
			}
			b.ReportAllocs()
			for b.Loop() {
				if !plan.safe(g.forward, entry, x, nil) {
					b.Fatal("lost live loan at a join")
				}
			}
		})
	}
}
