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

// Cross-check forward provenance against backward demand on graphs with
// joins, cycles, simultaneous accesses and fresh bindings. A fallthrough
// edge keeps every generated point reachable from entry.
func FuzzJoinedLoans(f *testing.F) {
	initReleaseTestTypes()
	ptr := types.NewPtr(types.Types[types.TINT])
	slice := types.NewSlice(types.Types[types.TINT])
	f.Add([]byte{255, 1, 255, 4, 255, 2})
	f.Add([]byte{255, 1, 255, 12, 255, 2})
	f.Add([]byte{255, 1, 255, 4, 255, 12, 255, 2})
	f.Add([]byte{255, 1, 255, 2, 255, 4})
	f.Add([]byte{0, 1, 255, 4})
	f.Add([]byte{0, 1, 0, 12, 0, 17})
	f.Add([]byte{4, 1, 4, 2, 0, 64, 3, 4, 2, 2})
	f.Add([]byte{0, 0, 2, 1, 3, 2, 1, 8, 5, 4})
	// Re-enter a declaration with and without an initial binding.
	f.Add([]byte{255, 1, 255, 4, 3, 0})
	f.Add([]byte{255, 1, 255, 4, 3, 1})
	f.Fuzz(func(t *testing.T, b []byte) {
		n := min(len(b)/2, 64)
		if n == 0 {
			return
		}
		x, a, z := new(ir.Name), new(ir.Name), new(ir.Name)
		places := [...]loan{{root: a, hi: 1}, {root: a, lo: 1, hi: 2}, {root: z, hi: 1}}
		plan := joinedLoan{decl: new(ir.AssignStmt), sources: make(map[*ir.AssignStmt]loan)}
		forward := forwardFlow{stmt: make(map[*flowPoint]ir.Node), next: make(map[*flowPoint][]*flowPoint)}
		g := flowGraph{forward: &forward, uses: map[*ir.Name][]*flowPoint{x: nil, a: nil, z: nil}}
		points := make([]flowPoint, n+1)
		sites := make([]ir.Node, n)
		forward.stmt[&points[0]] = plan.decl
		g.edge(&points[0], &points[1])
		if b[2*n-2] == byte(n) {
			g.edge(&points[n], &points[0])
			if b[2*n-1]&1 != 0 {
				plan.sources[plan.decl] = places[0]
			}
		}
		for i := range n {
			p := &points[i+1]
			if i+1 < n {
				g.edge(p, &points[i+2])
			}
			if k := int(b[2*i]); k < n {
				g.edge(p, &points[k+1])
			}
			flags := b[2*i+1]
			if flags&3 != 0 {
				as := new(ir.AssignStmt)
				forward.stmt[p] = as
				plan.sources[as] = places[flags&3-1]
				continue
			}
			for j, name := range []*ir.Name{x, a, z} {
				bits := flags >> (2*j + 2) & 3
				if bits != 0 {
					if name == x {
						sites[i] = ir.NewIndexExpr(src.NoXPos, x, ir.NewInt(src.NoXPos, 0))
					}
					access := loan{root: name, hi: 1}
					if name == a {
						switch b[2*i] >> 6 {
						case 1:
							access.lo, access.hi = 1, 2
						case 2:
							access.hi = -1
						case 3:
							access.hi = 2
						}
					}
					g.access(p, flowAccess{loan: access, read: bits == 1})
				}
			}
		}
		entry := &points[0]
		for _, typ := range []*types.Type{ptr, slice} {
			x.SetType(typ)
			zero := typ == slice && plan.sources[plan.decl].root == nil
			if zero {
				x.Class = ir.PAUTO
				plan.decl.X = x
				plan.decl.SetInit(ir.Nodes{ir.NewDecl(src.NoXPos, ir.ODCL, x)})
			}
			want, onlyA, onlyZ := selectionModel(b[:2*n], zero)
			if typ == slice {
				plan.fixedHeaders = true
				plan.roots = map[*ir.Name]bool{a: true, z: true}
				plan.origins = make(map[ir.Node]*ir.Name)
				forward.events = make(map[ir.Node]*flowPoint)
				for i, idx := range sites {
					if idx != nil {
						forward.events[idx] = &points[i+1]
						plan.origins[idx] = nil
					}
				}
			}
			inferred := plan.safe(&forward, entry, x, nil)
			if !inferred {
				// Audit failed loans independently of partial predictions.
				plan.origins = nil
			}
			audited := true
			for _, place := range places {
				if !plan.verify(&g, entry, x, place, nil) {
					audited = false
					break
				}
			}
			if inferred != want || audited != want {
				t.Fatalf("%v inferred=%t audited=%t want=%t graph=%x", typ, inferred, audited, want, b[:2*n])
			}
			if inferred && typ == slice {
				var gotA, gotZ uint64
				for i, idx := range sites {
					switch plan.origins[idx] {
					case a:
						gotA |= 1 << i
					case z:
						gotZ |= 1 << i
					}
				}
				if gotA != onlyA || gotZ != onlyZ {
					t.Fatalf("unique origins %x/%x, want %x/%x, graph=%x", gotA, gotZ, onlyA, onlyZ, b[:2*n])
				}
			}
		}
	})
}

// selectionModel computes transitive closure directly from the input
// bytes. Cut edges into a new binding. The remaining paths describe the
// lifetime of one selection. Each row fits in a word.
func selectionModel(b []byte, zero bool) (safe bool, onlyA, onlyZ uint64) {
	n := len(b) / 2
	var reaches [64]uint64
	var uses, writes uint64
	for i := range n {
		bit := uint64(1) << i
		reaches[i] = bit
		for _, j := range [...]int{i + 1, int(b[2*i])} {
			if j >= n {
				continue
			}
			if b[2*j+1]&3 == 0 {
				reaches[i] |= 1 << j
			}
		}
		flags := b[2*i+1]
		if flags&3 == 0 && flags&12 != 0 {
			uses |= bit
			if flags&8 != 0 {
				writes |= bit
			}
		}
	}
	for k := range n {
		for i := range n {
			if reaches[i]&(1<<k) != 0 {
				reaches[i] |= reaches[k]
			}
		}
	}

	// An unbound declaration can supply only a nil slice header.
	// The other three entries stand for
	// the first and second byte of a, and the only byte of z.
	var active [4]uint64
	if b[1]&3 == 0 {
		start := 0
		if b[2*n-2] == byte(n) && b[2*n-1]&1 != 0 {
			start = 1
		}
		active[start] = reaches[0]
	}
	for i := range n {
		if source := b[2*i+1] & 3; source != 0 {
			active[source] |= reaches[i]
		}
	}
	safe = zero || active[0]&uses == 0
	for i := range n {
		flags := b[2*i+1]
		if flags&3 != 0 {
			continue
		}
		bit := uint64(1) << i
		for source := 1; source <= 3; source++ {
			if active[source]&bit == 0 {
				continue
			}
			mode := flags >> 4 & 3
			if source == 3 {
				mode = flags >> 6
			} else if part := int(b[2*i] >> 6); part < 2 && part+1 != source {
				continue
			}
			// A read through the owner conflicts only with an
			// exclusive use. A write conflicts with every use.
			if mode == 1 && reaches[i]&writes != 0 || mode > 1 && reaches[i]&uses != 0 {
				safe = false
			}
		}
	}
	// Both projections of a have the same header. Keep only uses
	// reached by exactly one of the two underlying names.
	a, z := active[1]|active[2], active[3]
	return safe, uses & a &^ (z | active[0]), uses & z &^ (a | active[0])
}

// Use a bit matrix to compute all connected borrowers independently
// of the work list used by the checker. A missing plan in any connected
// component must make that whole component unavailable.
func FuzzLoanPeers(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte{129, 2, 3, 4, 5, 6, 7, 0})
	f.Add([]byte{128, 1, 2, 3, 0, 3, 3, 3})
	f.Fuzz(func(t *testing.T, b []byte) {
		n := min(len(b), 32)
		var names [32]ir.Name
		var reach [32]uint32
		var missing uint32
		peers := make(loanPeers)
		plans := make(map[*ir.Name]*joinedLoan)
		for i, c := range b[:n] {
			x := &names[i]
			if c&128 != 0 {
				missing |= 1 << i
			} else {
				plans[x] = new(joinedLoan)
			}
			j := int(c&31) % n
			y := &names[j]
			peers[x] = append(peers[x], y)
			peers[y] = append(peers[y], x)
			reach[i] |= 1<<i | 1<<j
			reach[j] |= 1 << i
		}
		for k := range n {
			for i := range n {
				if reach[i]&(1<<k) != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		peers.prune(plans)
		for i := range n {
			if (plans[&names[i]] == nil) != (reach[i]&missing != 0) {
				t.Fatalf("borrower %d, graph %x", i, b[:n])
			}
		}
	})
}

// Keep the original plans while changing one lowered operation or
// cleanup root. The backward audit must reconstruct the entire chain.
func TestJoinedCopyAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.copy", "copy")
	typ := types.NewSlice(types.Types[types.TINT])
	fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
	slot := func(name string, source ir.Node) (*ir.Name, *ir.AssignStmt) {
		v := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		v.Curfn, v.Class = fn, ir.PAUTO
		as := ir.NewAssignStmt(pos, v, source)
		as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, v)})
		if source != nil {
			as.Def = true
			v.Defn = as
		}
		fn.Dcl = append(fn.Dcl, v)
		return v, as
	}
	a, left := slot("a", nil)
	b, right := slot("b", nil)
	x, decl := slot("x", nil)
	y, first := slot("y", x)
	z, second := slot("z", y)
	selectX := ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{ir.NewAssignStmt(pos, x, a)}, ir.Nodes{ir.NewAssignStmt(pos, x, b)})
	use := ir.NewUnaryExpr(pos, ir.OCLEAR, z)
	fn.Body = ir.Nodes{left, right, decl, selectX, first, second, use}
	plans := inferJoinedLoans(fn, nil, nil, frameDefs{a: left, b: right})
	valid := func() bool { return verifyJoinedLoans(fn, plans, nil) }
	if len(plans) != 3 || !valid() {
		t.Fatal("valid copy chain rejected")
	}
	for _, v := range []*ir.Name{a, b, x, y} {
		fn.Body[6] = ir.NewBlockStmt(pos, ir.Nodes{ir.NewUnaryExpr(pos, ir.OCLEAR, v), use})
		if valid() {
			t.Errorf("missed write through %v", v)
		}
	}
	// Reusing the parent is safe exactly after the last descendant use.
	rebind := ir.NewAssignStmt(pos, x, b)
	plans[x].sources[rebind] = whole(b)
	fn.Body[6] = ir.NewBlockStmt(pos, ir.Nodes{use, rebind})
	if !valid() {
		t.Error("rejected rebinding after last use")
	}
	fn.Body[6] = ir.NewBlockStmt(pos, ir.Nodes{rebind, use})
	if valid() {
		t.Error("accepted rebinding before last use")
	}
	delete(plans[x].sources, rebind)
	fn.Body[6] = use
	second.Y = x
	if valid() {
		t.Error("accepted changed parent")
	}
	second.Y = y
	plans[z].roots = map[*ir.Name]bool{a: true}
	if valid() {
		t.Error("accepted missing cleanup root")
	}
	plans[z].roots = plans[x].roots
	plans[y].parent = nil
	if valid() {
		t.Error("accepted missing copy edge")
	}
	plans[y].parent = x
	if !valid() {
		t.Error("restored chain rejected")
	}
	window := ir.NewSliceExpr(pos, ir.OSLICE3, y, nil, ir.NewInt(pos, 1), ir.NewInt(pos, 2))
	window.SetType(typ)
	window.SetBounded(true)
	second.Y = window
	if valid() {
		t.Error("accepted slice in place of a copy")
	}
	proof := savedWindow(window)
	plans[z].window = &proof
	if !valid() {
		t.Fatal("rejected checked view")
	}
	window.Max = ir.NewInt(pos, 3)
	if valid() {
		t.Error("accepted changed capacity")
	}
	window.Max = proof.max
	window.SetBounded(false)
	if valid() {
		t.Error("accepted lost bounds proof")
	}
	second.Y = y
	plans[z].window = nil
	delete(plans, z)
	if valid() {
		t.Error("accepted untracked copy")
	}
}

// A valid loan can still refer to the wrong source for a bounds proof.
// Reorder bindings without changing their identities or the set of roots.
func TestJoinedOriginAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.origin", "origin")
	typ := types.NewSlice(types.Types[types.TINT])
	fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
	slot := func(name string, size int64) (*ir.Name, *ir.AssignStmt) {
		x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		x.Curfn, x.Class = fn, ir.PAUTO
		as := ir.NewAssignStmt(pos, x, nil)
		as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, x)})
		if size > 0 {
			m := ir.NewMakeExpr(pos, ir.OMAKESLICE, ir.NewInt(pos, size), nil)
			m.SetType(typ)
			as.Y, as.Def, x.Defn = m, true, as
		}
		fn.Dcl = append(fn.Dcl, x)
		return x, as
	}
	a, left := slot("a", 3)
	b, right := slot("b", 1)
	x, decl := slot("x", 0)
	long, short := ir.NewAssignStmt(pos, x, a), ir.NewAssignStmt(pos, x, b)
	idx := ir.NewIndexExpr(pos, x, ir.NewInt(pos, 2))
	idx.SetType(typ.Elem())
	store := ir.NewAssignStmt(pos, idx, ir.NewInt(pos, 42))
	fn.Body = ir.Nodes{left, right, decl, long, store, short}
	plans := inferJoinedLoans(fn, nil, nil, frameDefs{a: left, b: right})
	valid := func() bool { return verifyJoinedLoans(fn, plans, nil) }
	if plans[x] == nil || plans[x].origins[idx] != a || !valid() {
		t.Fatal("missing unique source at store")
	}
	fn.Body[3], fn.Body[5] = short, long
	if valid() {
		t.Error("accepted shorter source")
	}
	fn.Body = ir.Nodes{left, right, decl, long, ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{short}, nil), store}
	if valid() {
		t.Error("accepted ambiguous source at join")
	}
	fn.Body = ir.Nodes{left, right, decl, long, ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 2), ir.Nodes{store, short}, false)}
	if valid() {
		t.Error("accepted shorter source across backedge")
	}
}

// A late pass can change the origin or a single endpoint without
// changing the set of selected names. A fresh proof of the rewritten
// program alone cannot validate the earlier bounds decisions.
func TestFrameWindowAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.windows", "windows")
	typ := types.NewSlice(types.Types[types.TINT])
	fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), types.NewSignature(nil, nil, nil))
	slot := func(name string) (*ir.Name, *ir.AssignStmt) {
		x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		x.Class, x.Curfn = ir.PAUTO, fn
		as := ir.NewAssignStmt(pos, x, nil)
		as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, x)})
		fn.Dcl = append(fn.Dcl, x)
		return x, as
	}
	a, left := slot("a")
	b, right := slot("b")
	x, decl := slot("x")
	w := ir.NewSliceExpr(pos, ir.OSLICE3, a, nil, ir.NewInt(pos, 1), ir.NewInt(pos, 2))
	w.SetType(typ)
	w.SetBounded(true)
	as := ir.NewAssignStmt(pos, x, w)
	other := ir.NewAssignStmt(pos, x, b)
	use := ir.NewUnaryExpr(pos, ir.OCLEAR, x)
	fn.Body = ir.Nodes{left, right, decl, as, use, other, ir.NewUnaryExpr(pos, ir.OCLEAR, x)}
	plans := inferJoinedLoans(fn, nil, nil, frameDefs{a: left, b: right})
	facts := ir.Package{PackageOwnership: new(ir.PackageOwnership)}
	recordSelections(&facts, fn, plans)
	saved := facts.OwnershipSelections[fn]
	if saved[x].Decl != decl {
		t.Fatal("missing checked window")
	}
	valid := func() bool {
		audit := fixedAudit{owners: map[*ir.Name]frameOwner{a: {def: left}, b: {def: right}}}
		audit.findSelections(fn, saved)
		return audit.problem == "" && audit.selections[x] != nil
	}
	if !valid() {
		t.Fatal("rejected original window")
	}
	w.X = b
	if valid() {
		t.Error("accepted changed source")
	}
	w.X = a
	limit := w.Max
	w.Max = ir.NewInt(pos, 3)
	if valid() {
		t.Error("accepted changed capacity")
	}
	w.Max = limit
	w.SetBounded(false)
	if valid() {
		t.Error("accepted missing bounds proof")
	}
	w.SetBounded(true)
	fn.Body[3] = ir.NewBlockStmt(pos, nil)
	if valid() {
		t.Error("accepted removed window")
	}
	fn.Body[3] = as
	if !valid() {
		t.Error("did not restore original proof")
	}
}
