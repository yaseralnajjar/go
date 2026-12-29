// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Fa_nodes makes trees and lists whose nodes refer to each other in both directions, in
// different orders. If the children are there before their parent, each subtree is a family
// of its own first.
package main

import (
	"fmt"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
)

type node struct {
	left, right, up *node
	id, check       int
}

//go:noinline
func newNode(id int) *node { return &node{id: id, check: ^id} }

// childrenFirst makes a tree from its leaves to its root.
func childrenFirst(depth, id int) *node {
	n := newNode(id)
	if depth > 0 {
		n.left, n.right = childrenFirst(depth-1, 2*id), childrenFirst(depth-1, 2*id+1)
		n.left.up, n.right.up = n, n
	}
	return n
}

// oneByOne is childrenFirst, but each child refers to its parent before the other is there.
func oneByOne(depth, id int) *node {
	n := newNode(id)
	if depth > 0 {
		n.right = oneByOne(depth-1, 2*id+1)
		n.right.up = n
		n.left = oneByOne(depth-1, 2*id)
		n.left.up = n
	}
	return n
}

// parentFirst makes a tree from its root to its leaves.
func parentFirst(up *node, depth, id int) *node {
	n := newNode(id)
	n.up = up
	if depth > 0 {
		n.left = parentFirst(n, depth-1, 2*id)
		n.right = parentFirst(n, depth-1, 2*id+1)
	}
	return n
}

// verify returns the number of the nodes of a tree.
func (n *node) verify(up *node) int {
	if n == nil {
		return 0
	}
	live.Check(n.check == ^n.id && n.up == up, "node")
	return 1 + n.left.verify(n) + n.right.verify(n)
}

// rotate makes the right child of n the root of the tree.
func (n *node) rotate() *node {
	r := n.right
	n.right = r.left
	if n.right != nil {
		n.right.up = n
	}
	r.left, r.up, n.up = n, n.up, r
	return r
}

func trees(round int) {
	for depth := range 6 {
		size := 2<<depth - 1
		for _, n := range []*node{childrenFirst(depth, 1), oneByOne(depth, 1), parentFirst(nil, depth, 1)} {
			live.Check(n.verify(nil) == size, "tree")
			if depth < 2 {
				continue
			}
			n = n.rotate()
			live.Check(n.verify(nil) == size, "rotated tree")
			if round%2 == 0 {
				part := n.left
				n.left, part.up = nil, nil
				live.Check(part.verify(nil)+n.verify(nil) == size, "parts")
			}
		}
	}
}

// inner keeps a node in the middle, which keeps all others.
func inner(round int) {
	n := childrenFirst(4, 1).left.right
	for n.up != nil {
		n = n.up
	}
	live.Check(n.verify(nil) == 31, "tree from below")
}

type link struct {
	prev, next *link
	id, check  int
}

//go:noinline
func newLink(id int) *link { return &link{id: id, check: ^id} }

func appended(size int) *link {
	first := newLink(0)
	last := first
	for i := 1; i < size; i++ {
		l := newLink(i)
		last.next, l.prev = l, last
		last = l
	}
	return first
}

func prepended(size int) *link {
	first := newLink(size - 1)
	for i := size - 2; i >= 0; i-- {
		l := newLink(i)
		l.next, first.prev = first, l
		first = l
	}
	return first
}

// joined makes a list of lists that are there before.
func joined(size int) *link {
	if size < 4 {
		return appended(size)
	}
	a, b := joined(size/2), joined(size-size/2)
	last := a
	for last.next != nil {
		last = last.next
	}
	for l := b; l != nil; l = l.next {
		l.id += size / 2
		l.check = ^l.id
	}
	last.next, b.prev = b, last
	return a
}

func (l *link) verify(size int) {
	n := 0
	for prev := (*link)(nil); l != nil; prev, l = l, l.next {
		live.Check(l.id == n && l.check == ^n && l.prev == prev, "link")
		n++
	}
	live.Check(n == size, "list")
}

func lists(int) {
	for _, size := range []int{1, 2, 3, 10, 40} {
		appended(size).verify(size)
		prepended(size).verify(size)
		joined(size).verify(size)
	}
}

// measure prints how long it takes to make and free large structures. The time of a node
// must not depend much on their number.
func measure(name string, sizes []int, f func(size int)) {
	fmt.Printf("%s:", name)
	for _, size := range sizes {
		start := time.Now()
		f(size)
		fmt.Printf(" %d: %d ns/node", size, time.Since(start).Nanoseconds()/int64(size))
	}
	fmt.Println()
	if _, fault := check(); fault != "" {
		panic(name + ": " + fault)
	}
}

func main() {
	live.Main("trees", trees)
	live.Main("inner", inner)
	live.Main("lists", lists)
	sizes := []int{1000, 10000, 50000}
	measure("appended", sizes, func(size int) { appended(size).verify(size) })
	measure("prepended", sizes, func(size int) { prepended(size).verify(size) })
	measure("joined", sizes, func(size int) { joined(size).verify(size) })
	depths := []int{1<<10 - 1, 1<<13 - 1, 1<<16 - 1}
	depth := func(size int) (d int) {
		for size > 1 {
			size /= 2
			d++
		}
		return d
	}
	measure("children first", depths, func(size int) {
		live.Check(childrenFirst(depth(size), 1).verify(nil) == size, "large tree")
	})
	measure("parent first", depths, func(size int) {
		live.Check(parentFirst(nil, depth(size), 1).verify(nil) == size, "large tree")
	})
	live.Main("trees", trees)
	if _, fault := check(); fault != "" {
		panic(fault)
	}
	fmt.Println("ok")
}

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)
