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

// At each level two arrays name any two arrays from the preceding
// level. Compare the captured leaf with a walk over the original edge
// numbers. Repeated edges must neither duplicate a leaf nor change its
// identity when the path crosses a second worker boundary.
func FuzzSharedRecordPaths(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.graph", "graph")
	sig := types.NewSignature(nil, nil, nil)
	ptr := types.NewPtr(types.Types[types.TINT])
	for i := range 16 {
		f.Add([]byte{byte(i), 6, 9}, uint16(i), i%2 == 0)
	}
	f.Fuzz(func(t *testing.T, edges []byte, path uint16, child bool) {
		if len(edges) > 14 {
			return
		}
		old := types.LocalPkg
		types.LocalPkg = pkg
		defer func() { types.LocalPkg = old }()
		main := ir.NewFunc(pos, pos, pkg.Lookup("entry"), sig)
		main.Dcl = make([]*ir.Name, 0, 8)
		roots := make(localRecords)
		var names [2]*ir.Name
		for i := range names {
			names[i] = main.NewLocal(pos, pkg.LookupNum("p", i), ptr)
		}
		inputs := names
		ir.WithFunc(main, func() {
			for level, mask := range edges {
				previous := names
				typ := types.NewArray(previous[0].Type(), 2)
				types.CalcSize(typ)
				for i := range names {
					x := main.NewLocal(pos, pkg.LookupNum("a", level*2+i), typ)
					lit := ir.NewCompLitExpr(pos, ir.OARRAYLIT, typ, ir.Nodes{previous[mask>>(2*i)&1], previous[mask>>(2*i+1)&1]})
					lit.SetTypecheck(1)
					roots[x] = roots.sharedRecord(main, lit, &main.Body)
					names[i] = x
				}
			}
		})
		if len(edges) == 0 {
			return
		}
		if len(main.Body) != 4 {
			t.Fatalf("materialized %d leaves, want 4", len(main.Body))
		}
		parent := ir.NewFunc(pos, pos, pkg.Lookup("parent"), sig)
		parent.ClosureParent = main
		worker := parent
		if child {
			worker = ir.NewFunc(pos, pos, pkg.Lookup("child"), sig)
			worker.ClosureParent = parent
		}
		id := path & 1
		root := captureLocal(worker, names[id])
		roots[root] = roots[names[id]]
		var expr ir.Node = root
		for level := len(edges) - 1; level >= 0; level-- {
			path >>= 1
			index := path & 1
			id = (uint16(edges[level]) >> (2*id + index)) & 1
			at := ir.NewIndexExpr(pos, expr, ir.NewInt(pos, int64(index)))
			at.SetType(expr.Type().Elem())
			at.SetTypecheck(1)
			expr = at
		}
		ret := ir.NewReturnStmt(pos, ir.Nodes{expr})
		worker.Body = ir.Nodes{ret}
		(&recordGraph{roots: roots}).projectShared(worker, nil)
		x, ok := ret.Results[0].(*ir.Name)
		if !ok || x.Curfn != worker || !x.IsClosureVar() || x.Outer.Curfn != worker.ClosureParent {
			t.Fatalf("lost worker capture for %x", edges)
		}
		def := x.Canonical().Defn.(*ir.AssignStmt)
		if def.Y != inputs[id] {
			t.Fatalf("edges %x: captured %v, want %v", edges, def.Y, inputs[id])
		}
	})
}

// Walk the numbered graph independently of the compiler. A borrow
// freezes exactly the edges traversed, even when a path loops back
// through the same node or reaches a node through two incoming links.
func FuzzSharedRecordLoans(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.edges", "edges")
	node := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Node")))
	ptr := types.NewPtr(node)
	fields := []*types.Field{
		types.NewField(pos, pkg.Lookup("Left"), ptr),
		types.NewField(pos, pkg.Lookup("Right"), ptr),
		types.NewField(pos, pkg.Lookup("Value"), types.NewPtr(types.Types[types.TINT])),
	}
	node.SetUnderlying(types.NewStruct(fields))
	types.CalcSize(node)
	for i := range 8 {
		f.Add(uint64(0x123456789abcdef0), uint32(0xf0f0), uint8(i), uint8(23))
	}
	f.Fuzz(func(t *testing.T, links uint64, bits uint32, root, depth uint8) {
		var nodes [8]*localRecord
		for i := range nodes {
			nodes[i] = newRecord(nil, nil)
		}
		next := func(i, j int) int { return int(links>>(6*i+3*j)) & 7 }
		for i, r := range nodes {
			for j := range 2 {
				r.children[recordKey{field: fields[j]}] = nodes[next(i, j)]
			}
		}
		x := ir.NewNameAt(pos, pkg.Lookup("x"), ptr)
		i := int(root & 7)
		g := recordGraph{roots: localRecords{x: nodes[i]}, loans: make(map[recordPlace]*recordLoan)}
		var expr ir.Node = x
		for step := 0; step <= int(depth%33); step++ {
			edge := 2
			if step != int(depth%33) {
				edge = int(bits>>step) & 1
			}
			field := fields[edge]
			sel := ir.NewSelectorExpr(pos, ir.ODOTPTR, expr, field.Sym)
			sel.Selection = field
			sel.SetType(field.Type)
			sel.SetTypecheck(1)
			expr = sel
		}
		// The high 16 bits select edges to redirect. Three independent
		// decisions control disjoint groups of nodes. Enumerate all
		// assignments and accumulate the union at one launch.
		var want [8][3]bool
		site := ir.NewGoDeferStmt(pos, ir.OGO, nil)
		tests := [3]*recordTest{{}, {}, {}}
		check := func(mask int) {
			view := recordProjection{roots: g.roots, choices: make(map[*recordTest]bool)}
			for i, test := range tests {
				view.choices[test] = mask&(1<<i) != 0
			}
			t.Helper()
			i := int(root & 7)
			for step := 0; step < int(depth%33); step++ {
				j := int(bits>>step) & 1
				want[i][j] = true
				if mask&(1<<(i%len(tests))) != 0 && links>>(48+2*i+j)&1 != 0 {
					j ^= 1
				}
				i = next(i, j)
			}
			want[i][2] = true
			g.borrow(view, expr, site)
			if l := g.loans[recordPlace{root: x}]; l == nil || !l.sites[site] {
				t.Fatal("root left unprotected")
			}
			for i, r := range nodes {
				for j, field := range fields {
					p := recordPlace{parent: r, key: recordKey{field: field}}
					l := g.loans[p]
					if got := l != nil && l.sites[site]; got != want[i][j] {
						t.Fatalf("choices %03b node %d edge %d: loan=%t, want %t", mask, i, j, got, want[i][j])
					}
				}
			}
		}
		check(0)
		for i, r := range nodes {
			for j := range 2 {
				if links>>(48+2*i+j)&1 != 0 {
					c := &recordChoice{test: tests[i%len(tests)], yes: nodes[next(i, j^1)], no: nodes[next(i, j)]}
					r.children[recordKey{field: fields[j]}] = &localRecord{choice: c}
				}
			}
		}
		g.loans = make(map[recordPlace]*recordLoan)
		want = [8][3]bool{}
		for mask := range 1 << len(tests) {
			check(mask)
		}
	})
}

func TestSharedRecordWaitAudit(t *testing.T) {
	t.Run("generation", testBorrowOrder)
	pos := src.NoXPos
	site := ir.NewGoDeferStmt(pos, ir.OGO, nil)
	wait := new(ir.RangeStmt)
	main := &ir.Func{Body: ir.Nodes{site, wait, new(ir.RangeStmt)}}
	tasks := taskChecks{borrowWaits: map[*ir.GoDeferStmt]ir.Node{site: wait}}
	if !tasks.verifyBorrowWaits(main, channelJoins{site: {at: 1}}) {
		t.Fatal("lost original join")
	}
	for _, joins := range []channelJoins{nil, {site: {at: 0}}, {site: {at: 2}}, {site: {at: 3}}, {site: {at: 1, waiter: site}}} {
		if tasks.verifyBorrowWaits(main, joins) {
			t.Fatal("accepted a missing, replaced or delegated wait")
		}
	}
}

// Use Go's parallel assignment itself as the oracle. Each step copies
// an inline matrix, redirects a pointer, then stores through both.
// The value store follows the copy while the pointer store still
// targets the original object. Aliased rows must stay independent.
func FuzzSharedRecordStores(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.shared.stores", "stores")
	leaf := types.NewPtr(types.Types[types.TINT])
	typ := types.NewArray(types.NewArray(leaf, 2), 2)
	types.CalcSize(typ)
	value := ir.NewNameAt(pos, pkg.Lookup("v"), typ)
	ptr := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewPtr(typ))
	deref := ir.NewStarExpr(pos, ptr)
	deref.SetType(typ)
	deref.SetTypecheck(1)
	at := func(base ir.Node, row, col int64) ir.Node {
		for _, i := range []int64{row, col} {
			idx := ir.NewIndexExpr(pos, base, ir.NewInt(pos, i))
			idx.SetType(base.Type().Elem())
			idx.SetTypecheck(1)
			base = idx
		}
		return base
	}
	type matrix [2][2]*ir.Name
	read := func(r *localRecord) (out matrix) {
		for i := range out {
			row := r.children[recordKey{index: int64(i)}]
			for j := range out[i] {
				out[i][j] = row.fields[recordKey{index: int64(j)}]
			}
		}
		return
	}
	for i := range 16 {
		f.Add([]byte{byte(i), 0xff, 0x21, 0x7e})
	}
	f.Fuzz(func(t *testing.T, steps []byte) {
		if len(steps) > 64 {
			return
		}
		var nodes [2]*localRecord
		var objects [2]matrix
		for k := range nodes {
			r := newRecord(nil, nil)
			for i := range int64(2) {
				row := newRecord(nil, nil)
				for j := range int64(2) {
					x := ir.NewNameAt(pos, pkg.LookupNum("cell", 4*k+2*int(i)+int(j)), leaf)
					row.fields[recordKey{index: j}] = x
					objects[k][i][j] = x
				}
				r.children[recordKey{index: i}] = row
			}
			nodes[k] = r
		}
		g := recordGraph{roots: localRecords{value: nodes[0].snapshot(), ptr: nodes[1]}}
		v, p := objects[0], &objects[1]
		for n, code := range steps {
			k := int(code >> 4 & 1)
			i, j, u, w := int64(code&1), int64(code>>1&1), int64(code>>2&1), int64(code>>3&1)
			q := &objects[k]
			v, p, v[i][j], p[u][w] = *p, q, q[w][u], v[j][i]

			dst := ir.Nodes{value, ptr, at(value, i, j), at(deref, u, w)}
			stores := [4]graphStore{
				{record: g.roots[ptr].snapshot()},
				{record: nodes[k]},
				{leaf: read(nodes[k])[w][u]},
				{leaf: read(g.roots[value])[j][i]},
			}
			for k, x := range dst {
				addr, ok := g.roots.address(x)
				if !ok {
					t.Fatalf("step %d: missing address %d", n, k)
				}
				stores[k].addr = addr
			}
			for k, s := range stores {
				if !g.install(s, dst[k]) {
					t.Fatalf("step %d: rejected store %d", n, k)
				}
			}
			if read(g.roots[value]) != v || g.roots[ptr] != nodes[k] || read(nodes[0]) != objects[0] || read(nodes[1]) != objects[1] {
				t.Fatalf("step %d: incorrect binding after %x", n, steps[:n+1])
			}
		}
	})
}

// Compare the joined links with ordinary tuple assignment on every
// path. The child that did not run must have no influence on the join.
func FuzzSharedRecordBranches(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.branches", "branches")
	array := types.NewArray(types.NewPtr(types.Types[types.TINT]), 2)
	types.CalcSize(array)
	ptr := types.NewPtr(array)
	var direct, nested [4]ir.Node
	var initial [4]*localRecord
	var tests [3]*ir.Name
	roots := make(localRecords)
	var needed ir.NameSet
	for i := range direct {
		x := ir.NewNameAt(pos, pkg.LookupNum("p", i), ptr)
		direct[i] = x
		roots[x] = newRecord(nil, nil)
		initial[i] = roots[x]
		needed.Add(x)
	}
	// A copied array shares the compiler's original row until a store.
	// The concrete model always has four independent locations.
	table := types.NewArray(types.NewArray(ptr, 2), 1)
	types.CalcSize(table)
	index := func(x ir.Node, i int) ir.Node {
		at := ir.NewIndexExpr(pos, x, ir.NewInt(pos, int64(i)))
		at.SetType(x.Type().Elem())
		at.SetTypecheck(1)
		return at
	}
	row := newRecord(nil, nil)
	for i := range 2 {
		row.children[recordKey{index: int64(i)}] = initial[i]
		x := ir.NewNameAt(pos, pkg.LookupNum("a", i), table)
		roots[x] = newRecord(nil, nil)
		roots[x].children[recordKey{}] = row
		needed.Add(x)
		for j := range 2 {
			nested[2*i+j] = index(index(x, 0), j)
		}
	}
	for i := range tests {
		tests[i] = ir.NewNameAt(pos, pkg.LookupNum("cond", i), types.Types[types.TBOOL])
	}
	f.Add(uint64(0))
	f.Add(uint64(0x20a53bc5da078851))
	f.Add(uint64(0xabadf00d44ff1122))
	check := func(t *testing.T, input uint64, places [4]ir.Node, start [4]*localRecord) {
		t.Helper()
		// Each byte encodes two destinations and two sources.
		var ops [8]*ir.AssignListStmt
		for i := range ops {
			b := byte(input >> (8 * i))
			lhs := ir.Nodes{places[b&3], places[b>>2&3]}
			rhs := ir.Nodes{places[b>>4&3], places[b>>6]}
			ops[i] = ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		}
		arm := func(i int) ir.Nodes {
			child := ir.NewIfStmt(pos, tests[1+i/4], ir.Nodes{ops[i+1]}, ir.Nodes{ops[i+2]})
			return ir.Nodes{ops[i], child, ops[i+3]}
		}
		branch := ir.NewIfStmt(pos, tests[0], arm(0), arm(4))
		b := recordBranch{needed: needed, first: make(map[recordPlace]ir.Node), budget: 8 * recordCost(branch)}
		view := branchProjection(roots)
		d := b.fork(&view, branch)
		if d == nil {
			t.Fatal("valid branch rejected")
		}
		for mask := range 8 {
			view.choices = map[*recordTest]bool{d.test: mask&1 != 0, d.arms[0][0].test: mask&2 != 0, d.arms[1][0].test: mask&4 != 0}
			i := 0
			if mask&1 == 0 {
				i = 4
			}
			j := i + 1
			if mask&(2<<(i/4)) == 0 {
				j++
			}
			want := start
			for _, step := range []int{i, j, i + 3} {
				b := byte(input >> (8 * step))
				want[b%4], want[b/4%4] = want[b/16%4], want[b/64]
			}
			for k, x := range places {
				if view.link(view.place(x)) != want[k] {
					t.Fatalf("decisions %03b: wrong target for link %d", mask, k)
				}
			}
		}
	}
	f.Fuzz(func(t *testing.T, input uint64) {
		check(t, input, direct, initial)
		check(t, input, nested, [4]*localRecord{initial[0], initial[1], initial[0], initial[1]})
		for i := range 2 {
			if row.children[recordKey{index: int64(i)}] != initial[i] {
				t.Fatal("branch changed the original row")
			}
		}
	})
}

// Compare symbolic stores with Go's parallel assignment on a concrete
// graph. Destinations can coincide, or the first store can redirect the
// path used to evaluate the second. Enumerate all four choices on every
// input and check the complete edge set after each tuple.
func FuzzSharedRecordIndirect(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.indirect", "indirect")
	node := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Node")))
	ptr := types.NewPtr(node)
	next := types.NewField(pos, pkg.Lookup("Next"), ptr)
	node.SetUnderlying(types.NewStruct([]*types.Field{next}))
	types.CalcSize(node)
	key := recordKey{field: next}
	x := ir.NewNameAt(pos, pkg.Lookup("x"), ptr)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), ptr)
	var needed ir.NameSet
	needed.Add(x)
	needed.Add(y)
	step := func(base ir.Node) ir.Node {
		s := ir.NewSelectorExpr(pos, ir.ODOTPTR, base, next.Sym)
		s.Selection = next
		s.SetType(ptr)
		s.SetTypecheck(1)
		return s
	}
	f.Add(byte(0xe4), []byte{0, 1, 2, 3})
	f.Add(byte(0x39), []byte{3, 0, 3})
	f.Fuzz(func(t *testing.T, edges byte, ops []byte) {
		if len(ops) > 16 {
			return
		}
		var nodes [4]*localRecord
		var concrete [4][4]int
		for i := range nodes {
			nodes[i] = newRecord(nil, nil)
		}
		for i, n := range nodes {
			j := int(edges>>(2*i)) & 3
			n.children[key] = nodes[j]
			for k := range concrete {
				concrete[k][i] = j
			}
		}
		a, b := new(recordTest), new(recordTest)
		view := branchProjection(localRecords{
			x: {choice: &recordChoice{test: a, yes: nodes[1], no: nodes[0]}},
			y: {choice: &recordChoice{test: b, yes: nodes[3], no: nodes[2]}},
		})
		branch := recordBranch{needed: needed, first: make(map[recordPlace]ir.Node), budget: 4096}
		for i, op := range ops {
			l, r := ir.Node(x), ir.Node(y)
			if op&1 != 0 {
				l = step(l)
			}
			if op&2 != 0 {
				r = step(r)
			}
			stmt := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{step(l), step(r)}, ir.Nodes{step(y), step(x)})
			if !branch.redirect(&view, stmt, nil) {
				t.Fatalf("step %d rejected", i)
			}
			for mask := range concrete {
				want := &concrete[mask]
				p, q := mask&1, 2+mask/2
				u, v := p, q
				if op&1 != 0 {
					u = want[p]
				}
				if op&2 != 0 {
					v = want[q]
				}
				want[u], want[v] = want[q], want[p]
				read := view
				read.choices = map[*recordTest]bool{a: mask&1 != 0, b: mask&2 != 0}
				for j, r := range nodes {
					if got := read.link(recordPlace{parent: r, key: key}); got != nodes[want[j]] {
						t.Fatalf("step %d, decision %02b, node %d: want target %d", i, mask, j, want[j])
					}
				}
			}
		}
	})
}

// Enumerate six launches or drains on two reusable groups. For each
// prefix, scan forward from every launch for its first matching wait.
// This model does not use the compiler's pending lists or join table.
func testBorrowOrder(t *testing.T) {
	var groups [2]ir.Name
	for trace := range 1 << 12 {
		tasks := taskChecks{
			launches: make(map[*ir.GoDeferStmt]*ir.Name),
			waits:    make(map[ir.Node]*ir.Name),
		}
		main := new(ir.Func)
		for i := range 6 {
			op := trace >> (2 * i) & 3
			if op < 2 {
				site := ir.NewGoDeferStmt(src.NoXPos, ir.OGO, nil)
				tasks.launches[site] = &groups[op]
				main.Body.Append(site)
			} else {
				wait := new(ir.RangeStmt)
				tasks.waits[wait] = &groups[op-2]
				main.Body.Append(wait)
			}
		}
		order := tasks.borrowOrder(main)
		for i, stmt := range main.Body {
			order.advance(i, stmt)
			for j, n := range main.Body[:i+1] {
				site, ok := n.(*ir.GoDeferStmt)
				if !ok {
					continue
				}
				var want ir.Node
				for _, next := range main.Body[j+1 : i+1] {
					if tasks.waits[next] == tasks.launches[site] {
						want = next
						break
					}
				}
				ok = order.release(map[*ir.GoDeferStmt]bool{site: true})
				if ok != (want != nil) || tasks.borrowWaits[site] != want {
					t.Fatalf("trace %03x at %d: wrong join for launch %d", trace, i, j)
				}
			}
		}
	}
}

// Exhaust the undirected store graphs on four names. Repeatedly
// propagating each capture and exclusion across edges gives a reference
// independent of the compiler's component walk and traversal order.
func TestSharedBindingAudit(t *testing.T) {
	names := [...]*ir.Name{new(ir.Name), new(ir.Name), new(ir.Name), new(ir.Name)}
	edges := [...][2]int{{0, 1}, {0, 2}, {0, 3}, {1, 2}, {1, 3}, {2, 3}}
	for graph := range 1 << len(edges) {
		p := sharedBindings{peers: make(map[*ir.Name][]*ir.Name)}
		for i, e := range edges {
			if graph&(1<<i) != 0 {
				a, b := names[e[0]], names[e[1]]
				p.peers[a] = append(p.peers[a], b)
				p.peers[b] = append(p.peers[b], a)
			}
		}
		spread := func(mask int) int {
			for range len(names) - 1 {
				for i, e := range edges {
					bits := 1<<e[0] | 1<<e[1]
					if graph&(1<<i) != 0 && mask&bits != 0 {
						mask |= bits
					}
				}
			}
			return mask
		}
		for excluded := range 1 << len(names) {
			p.targets = nil
			for i, x := range names {
				if excluded&(1<<i) == 0 {
					p.targets.Add(x)
				}
			}
			for captured := range 1 << len(names) {
				var roots []*ir.Name
				for i, x := range names {
					if captured&(1<<i) != 0 {
						roots = append(roots, x)
					}
				}
				want := spread(captured) &^ spread(excluded)
				slots := p.components(roots)
				for i, x := range names {
					b := slots[x]
					if (b != nil) != (want&(1<<i) != 0) || b != nil && b.current != x {
						t.Fatalf("graph %06b, excluded %04b, captured %04b: wrong binding for %d, want set %04b", graph, excluded, captured, i, want)
					}
				}
			}
		}
	}
}
