// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"testing"
)

// Compare both walks with transitive closure. The first
// node defines a new instance and cannot connect two uses of the same
// loan. Edges may form loops, diamonds and disconnected components.
func FuzzBorrowStorePaths(f *testing.F) {
	f.Add([]byte{0, 2, 1, 0, 6, 0}) // write and read separated by a fresh binding
	f.Add([]byte{0, 0, 1, 2, 2, 0})
	f.Add([]byte{0, 0, 1, 0, 2, 1})
	f.Add([]byte{0, 0, 3, 1})
	f.Add([]byte{0, 0, 1, 0, 2, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(32, len(data)/2)
		if n < 2 {
			return
		}
		name := new(ir.Name)
		points := make([]flowPoint, n)
		g := flowGraph{branches: make(map[*flowPoint][]*flowPoint)}
		points[0].def = name
		root, child := new(reborrow), new(reborrow)
		child.parent = root
		readers := make(map[*flowPoint]bool)
		paths := make([]uint32, n)
		var reads, writes uint32
		stores := make([]borrowStore, n)
		for i := 0; i < n; i++ {
			p := &points[i]
			code := data[2*i]
			if i != 0 && code&1 != 0 {
				reads |= 1 << i
				readers[p] = true
			}
			if i != 0 && code&2 != 0 {
				writes |= 1 << i
				target := root
				if code&4 != 0 {
					target = child
				}
				store := &stores[i]
				store.point = p
				target.addStores(store, store)
			}
			paths[i] = 1 << i
			for _, edge := range []byte{code >> 3, data[2*i+1]} {
				j := int(edge) % n
				g.edge(p, &points[j])
				paths[i] |= 1 << j
			}
		}
		if reads == 0 || writes == 0 {
			return
		}
		for k := 1; k < n; k++ {
			for i := 1; i < n; i++ {
				if paths[i]&(1<<k) != 0 {
					paths[i] |= paths[k]
				}
			}
		}
		var shared uint32
		for i := 1; i < n; i++ {
			if reads&(1<<i) != 0 {
				shared |= paths[i] & writes
			}
			if paths[i]&reads != 0 {
				shared |= (1 << i) & writes
			}
		}
		if w := child.writes; w != nil {
			root.addStores(w.first, w.last)
		}
		root.writes.readers = readers
		search := borrowPaths{branches: g.branches}
		root.overlap = search.conflict(name, root)
		conflict := shared != 0
		if root.overlap != conflict {
			t.Fatalf("edges %x, reads %b, writes %b: overlap %t, want %t", data[:2*n], reads, writes, root.overlap, conflict)
		}

		// Replace every definite write with a call. Each call on a
		// conflicting path must prove both argument positions read-only.
		// The others need no proof, even if another call is shared.
		calls := make([]ir.CallExpr, n)
		for i := range stores {
			if stores[i].point != nil {
				calls[i].Args = ir.Nodes{name, name}
				stores[i].borrowCall = borrowCall{&calls[i], name}
			}
		}
		if search.conflict(name, root) {
			t.Fatal("potential writes require effect proofs")
		}
		for i := range calls {
			for arg := range calls[i].Args {
				want := shared&(1<<i) != 0
				if got := root.reads[borrowSite{&calls[i], name, arg}]; got != want {
					t.Fatalf("edges %x, reads %b, writes %b: call %d argument %d needs proof %t, want %t", data[:2*n], reads, writes, i, arg, got, want)
				}
			}
		}
	})
}

// A reader may conflict with an ancestor without conflicting with a
// sibling. Reuse the same scratch space after an early positive result.
func TestBorrowStoreIntervals(t *testing.T) {
	name := new(ir.Name)
	var root, left, right, leaf reborrow
	var paths borrowPaths
	var a, b, c borrowStore
	a.point, b.point, c.point = new(flowPoint), new(flowPoint), new(flowPoint)
	left.addStores(&a, &a)
	leaf.addStores(&b, &b)
	right.addStores(&c, &c)
	left.addStores(leaf.writes.first, leaf.writes.last)
	root.addStores(left.writes.first, left.writes.last)
	root.addStores(right.writes.first, right.writes.last)

	for _, tc := range []struct {
		candidate *reborrow
		want      [3]bool
	}{
		{&root, [3]bool{true, true, true}},
		{&left, [3]bool{true, true, false}},
		{&leaf, [3]bool{false, true, false}},
		{&right, [3]bool{false, false, true}},
	} {
		w := tc.candidate.writes
		for i, p := range []*flowPoint{a.point, b.point, c.point} {
			w.readers = map[*flowPoint]bool{p: true}
			if got := paths.conflict(name, tc.candidate); got != tc.want[i] {
				t.Fatalf("store %d: conflict %t, expected membership %v", i, got, tc.want)
			}
		}
	}
	b.point = nil
	root.writes.readers = map[*flowPoint]bool{new(flowPoint): true}
	if !paths.conflict(name, &root) {
		t.Fatal("accepted a store missing from the graph")
	}
}

func TestBorrowStoreDuplicate(t *testing.T) {
	g := flowGraph{valid: true}
	stmt := new(ir.AssignStmt)
	g.recordStore(stmt, new(reborrow))
	g.recordStore(stmt, new(reborrow))
	if g.valid {
		t.Fatal("accepted duplicate store")
	}
}

func TestBorrowCallBinding(t *testing.T) {
	g := flowGraph{valid: true}
	call, arg := new(ir.CallExpr), new(ir.Name)
	call.Args = ir.Nodes{arg, arg}
	c := new(reborrow)
	g.recordCall(call, arg, c)
	g.recordCall(call, arg, c)
	p := new(flowPoint)
	c.writes.readers = map[*flowPoint]bool{p: true}
	var paths borrowPaths
	if !paths.conflict(arg, c) {
		t.Fatal("accepted a call missing from the graph")
	}
	g.bindCall(call, arg, p)
	g.bindCall(call, arg, p)
	if !g.valid || c.writes.first != c.writes.last || paths.conflict(arg, c) || len(c.reads) != 2 {
		t.Fatal("repeated arguments must share a point and require both proofs")
	}
	g.bindCall(call, arg, new(flowPoint))
	if g.valid {
		t.Fatal("accepted the same call at two different points")
	}
}
