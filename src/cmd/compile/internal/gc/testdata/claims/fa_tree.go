// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Fa_tree makes trees whose nodes have pointers to their parents, and whose children are
// in slices or maps. For the families, main.node.parent is a path, and so are the
// elements of []*main.node and []main.entry.
package main

import (
	"fmt"
	"os"
	"slices"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

type node struct {
	id     int
	parent *node
	kids   []*node
	named  []entry
	byID   map[int]*node
	check  int
}

type entry struct {
	name string
	n    *node
}

func (n *node) ok() bool { return n.check == ^n.id }

//go:noinline
func newNode(id int) *node { return &node{id: id, check: ^id} }

// first adds a child that knows its parent already, and last one that gets to know it.
func (n *node) first(id int) *node {
	k := newNode(id)
	k.parent = n
	n.kids = append(n.kids, k)
	return k
}

func (n *node) last(id int) *node {
	k := newNode(id)
	n.kids = append(n.kids, k)
	k.parent = n
	return k
}

func (n *node) verify(size int) {
	live.Check(n.ok() && len(n.kids) == size, "node")
	for _, k := range n.kids {
		live.Check(k.ok() && k.parent == n, "child")
	}
}

func parentFirst(round int) {
	root := newNode(round)
	for i := range 20 {
		k := root.first(i)
		for j := range i % 4 {
			k.first(j).first(j)
		}
	}
	root.verify(20)
}

func parentLast(round int) {
	root := newNode(round)
	for i := range 20 {
		k := root.last(i)
		for j := range i % 4 {
			k.last(j).last(j)
		}
	}
	root.verify(20)
}

// bottomUp makes the children before their parents.
func bottomUp(round int) {
	var level []*node
	for i := range 27 {
		level = append(level, newNode(i))
	}
	for len(level) > 1 {
		var up []*node
		for part := range slices.Chunk(level, 3) {
			p := newNode(len(up))
			p.kids = slices.Clone(part)
			for _, k := range part {
				k.parent = p
			}
			up = append(up, p)
		}
		level = up
	}
	level[0].verify(3)
}

func literal(round int) {
	root := &node{id: round, check: ^round, kids: []*node{newNode(1), newNode(2), newNode(3)}}
	for _, k := range root.kids {
		k.parent = root
	}
	root.verify(3)
}

func sized(round int) {
	root := newNode(round)
	root.kids = make([]*node, 40)
	for i := range root.kids {
		root.kids[i] = newNode(i)
		root.kids[i].parent = root
	}
	root.verify(40)
}

// edit inserts and removes children at all places.
func edit(round int) {
	root := newNode(round)
	for i := range 12 {
		k := newNode(i)
		k.parent = root
		root.kids = slices.Insert(root.kids, (i*round)%(i+1), k)
	}
	root.verify(12)
	root.kids = slices.Delete(root.kids, round%5, round%5+3)
	root.kids[2].parent = nil
	root.kids = append(root.kids[:2], root.kids[3:]...)
	root.verify(8)
	slices.Reverse(root.kids)
	slices.SortFunc(root.kids, func(a, b *node) int { return a.id - b.id })
	root.verify(8)
}

// move keeps some of the children when the parent is gone, and gives others a new one.
func move(round int) {
	old, new := newNode(round), newNode(-round)
	for i := range 10 {
		old.first(i).last(i)
	}
	for _, k := range old.kids[:5] {
		k.parent = new
		new.kids = append(new.kids, k)
	}
	kept := old.kids[7]
	old.kids = slices.Clone(old.kids[5:])
	old = nil
	new.verify(5)
	live.Check(kept.ok() && kept.parent.ok() && kept.parent.kids[2] == kept, "child that is kept")
	kept.parent.verify(5)
}

func structs(round int) {
	root := newNode(round)
	for i := range 20 {
		k := newNode(i)
		root.named = append(root.named, entry{fmt.Sprint(i), k})
		k.parent = root
	}
	copy(root.named[3:], root.named[:15])
	for i, e := range root.named {
		live.Check(e.n.ok() && e.name == fmt.Sprint(e.n.id) && e.n.parent == root && (i < 3 || i == e.n.id+3 || i > 17), "entry")
	}
}

func smallMap(round int) {
	root := newNode(round)
	root.byID = map[int]*node{}
	for i := range 6 {
		k := newNode(i)
		root.byID[i] = k
		k.parent = root
	}
	for i, k := range root.byID {
		live.Check(k.ok() && k.id == i && k.parent == root, "child in a map")
	}
}

func largeMap(round int) {
	root := &node{id: round, check: ^round, byID: make(map[int]*node)}
	for i := range 300 {
		k := newNode(i)
		k.parent = root
		root.byID[i] = k
		if i%3 == 0 {
			delete(root.byID, i/2)
		}
	}
	for i, k := range root.byID {
		live.Check(k.ok() && k.id == i && k.parent == root, "child in a large map")
	}
}

func main() {
	failed := false
	for _, test := range []struct {
		name   string
		f      func(int)
		rounds int
	}{
		{"parent first", parentFirst, 500}, {"parent last", parentLast, 500}, {"bottom up", bottomUp, 500},
		{"literal", literal, 2000}, {"sized", sized, 500}, {"edit", edit, 2000}, {"move", move, 1000},
		{"structs", structs, 1000}, {"small map", smallMap, 1000}, {"large map", largeMap, 100},
		{"bottom up", bottomUp, 1}, {"bottom up", bottomUp, 5000}, {"bottom up", bottomUp, 5000}, {"none", func(int) {}, 1},
	} {
		before := lk_graph.Live()
		start := time.Now()
		for i := range test.rounds {
			test.f(i)
		}
		took := time.Since(start)
		time.Sleep(50 * time.Millisecond)
		left := lk_graph.Live() - before
		_, fault := check()
		fmt.Printf("%-12s %6d objects left, %v for a round %s\n", test.name, left, took/time.Duration(test.rounds), fault)
		if left > 100 || fault != "" {
			failed = true
		}
	}
	if failed {
		fmt.Println("FAIL")
		os.Exit(1)
	}
}

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)
