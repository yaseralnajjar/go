// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"strconv"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Compare backwards propagation with a forward search from every
// point, stopping at each new binding. Each point may access multiple
// elements. Use a nonzero base offset to exercise translation as well.
func FuzzProjectionLiveness(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("projection.live", "live")
	word := types.Types[types.TINT64]
	root := ir.NewNameAt(src.NoXPos, pkg.Lookup("p"), types.NewPtr(types.NewArray(word, 130)))
	x := ir.NewNameAt(src.NoXPos, pkg.Lookup("q"), types.NewPtr(types.NewArray(word, 128)))
	base := loan{root: root, lo: 8, hi: 1032}
	f.Add([]byte{1, 2, 0, 3, 3, 1, 3, 3, 4, 4, 4, 8})
	f.Add([]byte{1, 2, 1, 2, 0, 2, 0, 1, 8})
	f.Add([]byte{1, 3, 1, 2, 3, 16, 0, 3, 4})
	f.Add([]byte{1, 1, 9, 0, 0, 32})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data)/3, 32)
		if n == 0 {
			return
		}
		g := flowGraph{uses: map[*ir.Name][]*flowPoint{x: nil}}
		points := make([]flowPoint, n)
		for i := range points {
			p := &points[i]
			for _, j := range data[3*i : 3*i+2] {
				if int(j) < n {
					g.edge(p, &points[j])
				}
			}
			flags := data[3*i+2]
			if flags&16 != 0 {
				p.def = x
				continue
			}
			if flags&32 != 0 {
				g.access(p, flowAccess{loan: loan{root: x, hi: -1}})
			}
			for j := range 4 {
				if flags&(1<<j) != 0 {
					g.access(p, flowAccess{loan: loan{root: x, lo: int64(j) * 8, hi: int64(j+1) * 8}})
				}
			}
		}
		// A disconnected block can make the binding wide without
		// changing any answer in the independently explored graph.
		if data[0]&1 != 0 {
			extra := new(flowPoint)
			for j := int64(4); j < 80; j++ {
				g.access(extra, flowAccess{loan: loan{root: x, lo: j * 8, hi: (j + 1) * 8}})
			}
		}
		var live liveProjections
		for i := range points {
			var seen uint32
			var reachable func(int) byte
			reachable = func(k int) byte {
				if k >= n || seen&(1<<k) != 0 || data[3*k+2]&16 != 0 {
					return 0
				}
				seen |= 1 << k
				mask := data[3*k+2] & 15
				if data[3*k+2]&32 != 0 {
					return 15
				}
				return mask | reachable(int(data[3*k])) | reachable(int(data[3*k+1]))
			}
			want := reachable(i)
			for j := range 4 {
				access := loan{root: root, lo: int64(j+1) * 8, hi: int64(j+2) * 8}
				got := live.disjoint(&g, x, &points[i], base, access)
				// An absent fact never licenses an access.
				if got != (want != 0 && want&(1<<j) == 0) {
					t.Fatalf("%x: point %d element %d disjoint %v, reachable %04b", data, i, j, got, want)
				}
			}
		}
	})
}

// Compare both representations at the word boundary, then reuse the
// scratch space for a smaller binding. Alternate the translated base
// to check that a cached answer cannot follow a different origin.
func TestProjectionLimit(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("projection.limit", "limit")
	ptr := types.NewPtr(types.NewArray(types.Types[types.TUINT8], 128))
	p := ir.NewNameAt(src.NoXPos, pkg.Lookup("p"), ptr)
	base := loan{root: p, hi: 128}
	access := loan{root: p, lo: 64, hi: 65}
	var live liveProjections
	for _, n := range []int{64, 65, 96, 1} {
		q := ir.NewNameAt(src.NoXPos, pkg.Lookup("q"), ptr)
		g := flowGraph{uses: map[*ir.Name][]*flowPoint{q: nil}}
		at := new(flowPoint)
		for i := range n {
			g.access(at, flowAccess{loan: loan{root: q, lo: int64(i), hi: int64(i + 1)}})
		}
		for _, offset := range []int64{0, 64, 0} {
			translated := loan{root: p, lo: offset, hi: offset + 128}
			want := offset == 0 && n <= 64
			if live.disjoint(&g, q, at, translated, access) != want {
				t.Fatalf("%d parts at %d: want disjoint %v", n, offset, want)
			}
		}
		if !live.disjoint(&g, q, at, base, loan{root: p, lo: 127, hi: 128}) {
			t.Fatalf("lost disjoint access with %d parts", n)
		}
		for _, b := range []loan{base.unknown(), {root: p, hi: 128, ranged: true}, {root: p, hi: 128, viaRelay: true}} {
			if live.disjoint(&g, q, at, b, access) {
				t.Fatal("narrowed uncertain base")
			}
		}
		if live.disjoint(&g, q, at, base, base) {
			t.Fatal("allowed replacement")
		}
	}
}

// Repeatedly solve a loop with up to 64 distinct accesses. A change
// near the end must propagate around the backedge to the first use.
func BenchmarkProjectionLiveness(b *testing.B) {
	initReleaseTestTypes()
	pkg := types.NewPkg("bench.projection", "projection")
	ptr := types.NewPtr(types.NewArray(types.Types[types.TUINT8], 128))
	q := ir.NewNameAt(src.NoXPos, pkg.Lookup("q"), ptr)
	for _, n := range []int{8, 64, 256, 1024} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			g := flowGraph{uses: map[*ir.Name][]*flowPoint{q: nil}}
			points := make([]flowPoint, n)
			for i := range points {
				j := int64(i % 64)
				g.access(&points[i], flowAccess{loan: loan{root: q, lo: j, hi: j + 1}})
				g.edge(&points[i], &points[(i+1)%n])
			}
			var live liveProjections
			want := uint64(1)<<min(n, 64) - 1
			b.ReportAllocs()
			for b.Loop() {
				live.compute(q, g.uses[q])
				if live.live[&points[n-1]] != want {
					b.Fatal("incomplete backedge")
				}
			}
		})
	}
}

// Build several chains rooted at one array and write through their
// leaves after all the copies are in scope. Independently mark which
// chain needs each array element. The original pointer is read last,
// so every copy must borrow. A write by the owner just after a chain
// begins must also miss all elements already reserved at that point.
func FuzzProjectionCopies(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("projection.copies", "copies")
	word := types.Types[types.TINT]
	array := types.NewArray(word, 8)
	types.CalcSize(array)
	ptr := types.NewPtr(array)
	f.Add([]byte{0, 1, 1, 2, 3, 4})
	f.Add([]byte{0, 1, 1, 2, 3, 5})
	f.Add([]byte{7, 2, 4, 1})
	f.Add([]byte{15, 1, 4, 1})
	f.Add([]byte{15, 5, 31, 10})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data)/2, 8)
		if n == 0 {
			return
		}
		fn := pointerChain(pkg, 4*n)
		defs := fn.Body
		fn.Body = nil
		for _, x := range fn.Dcl {
			x.SetType(ptr)
		}
		root := fn.Dcl[0]
		cell := func(p *ir.Name, i int) ir.Node {
			x := ir.NewStarExpr(pos, p)
			x.SetType(array)
			at := ir.NewIndexExpr(pos, x, ir.NewInt(pos, int64(i)))
			at.SetType(word)
			at.SetTypecheck(1)
			return at
		}
		var stores ir.Nodes
		var reserved byte
		valid := true
		next := 0
		for i := range n {
			flags, mask := data[2*i], data[2*i+1]
			if mask == 0 {
				mask = 1
			}
			valid = valid && reserved&mask == 0
			reserved |= mask
			p := root
			for j := 0; j <= int(flags&3); j++ {
				def := defs[next].(*ir.AssignStmt)
				next++
				def.Y = p
				fn.Body.Append(def)
				p = fn.Dcl[next]
				if j == 0 && flags&4 != 0 {
					k := int(flags >> 3 & 7)
					valid = valid && reserved&(1<<k) == 0
					fn.Body.Append(ir.NewAssignStmt(pos, cell(root, k), ir.NewInt(pos, 1)))
				}
			}
			for k := range 8 {
				if mask&(1<<k) != 0 {
					stores.Append(ir.NewAssignStmt(pos, cell(p, k), ir.NewInt(pos, 2)))
				}
			}
		}
		fn.Dcl = fn.Dcl[:next+1]
		fn.Body.Append(stores...)
		fn.Body.Append(ir.NewAssignStmt(pos, ir.BlankNode, cell(root, 0)))
		ck := checker{fn: fn}
		loans := ck.inferReborrows()
		all := true
		for _, p := range fn.Dcl[1:] {
			all = all && loans[p] == whole(root)
		}
		if all != valid {
			t.Fatalf("%x: all copies borrow %v, want %v", data[:2*n], all, valid)
		}
	})
}

// A copy must account for every child interval, including the last.
// A missing use or broken edge must still reserve the whole array.
func TestProjectionCopyLimit(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("projection.child", "child")
	ptr := types.NewPtr(types.NewArray(types.Types[types.TUINT8], 128))
	root := ir.NewNameAt(src.NoXPos, pkg.Lookup("root"), ptr)
	x := ir.NewNameAt(src.NoXPos, pkg.Lookup("x"), ptr)
	y := ir.NewNameAt(src.NoXPos, pkg.Lookup("y"), ptr)
	for _, n := range []int{0, 1, 64, 65} {
		g := flowGraph{uses: map[*ir.Name][]*flowPoint{x: nil, y: nil}}
		at := &flowPoint{def: y}
		g.access(at, flowAccess{loan: whole(x)})
		for i := range n {
			g.access(new(flowPoint), flowAccess{loan: loan{root: y, lo: int64(i), hi: int64(i + 1)}})
		}
		a := &reborrow{place: whole(root), direct: true}
		b := &reborrow{place: whole(x), direct: true, parent: a}
		copies := map[*ir.Name]*reborrow{x: a, y: b}
		access := loan{root: root, lo: 64, hi: 65}
		for _, intact := range []bool{true, false} {
			if !intact {
				b.parent = nil
			}
			s := liveProjections{chain: []pointerCopy{{x, y}}, copies: copies}
			if s.disjoint(&g, x, at, whole(root), loan{root: root, lo: 127, hi: 128}) != (intact && n > 0) {
				t.Fatalf("lost child summary for %d parts, intact %v", n, intact)
			}
			want := intact && n > 0 && n <= 64
			if s.disjoint(&g, x, at, whole(root), access) != want {
				t.Fatalf("%d parts, intact %v: want disjoint %v", n, intact, want)
			}
		}
	}
}

// Separation only applies if every observed sibling is disjoint and
// the graph accounts for all stores. Check both observation orders.
func TestProjectionCopyGroup(t *testing.T) {
	for _, missing := range []bool{false, true} {
		for _, overlap := range []int{-1, 0, 1} {
			root := new(ir.Name)
			a, b, c := new(reborrow), new(reborrow), new(reborrow)
			a.place.root, b.place.root, c.place.root = root, root, root
			store := &borrowStore{point: new(flowPoint)}
			if missing {
				store.point = nil
			}
			a.addStores(store, store)
			var group sharedCopies
			group.observe(a, b, overlap != 0)
			group.observe(a, c, overlap != 1)
			group.resolve()
			want := !missing && overlap == -1
			if a.needed != want || b.needed != want || c.needed != want || a.overlap == want {
				t.Fatalf("missing %v overlap %d: want group accepted %v", missing, overlap, want)
			}
		}
	}
}
