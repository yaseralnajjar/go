// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Sc_trees removes the nodes of trees that have pointers to their parents one after the
// other, as a token.FileSet does. The time for each node must not grow with the tree.
package main

import (
	"fmt"
	"go/token"
	"os"
	"time"
)

type node struct {
	up, left, right *node
	v               int
}

//go:noinline
func build(up *node, lo, hi int) *node {
	if lo == hi {
		return nil
	}
	m := (lo + hi) / 2
	t := &node{up: up, v: m}
	t.left = build(t, lo, m)
	t.right = build(t, m+1, hi)
	return t
}

// first removes the first node.
func first(root **node) {
	at := root
	for (*at).left != nil {
		at = &(*at).left
	}
	x := *at
	*at = x.right
	if *at != nil {
		(*at).up = x.up
	}
	x.up, x.right = nil, nil
}

type list struct {
	next, prev *list
	v          int
}

func main() {
	failed := false
	try := func(name string, test func(n int) (add, remove time.Duration)) {
		var least time.Duration
		for _, n := range []int{250, 500, 1000, 2000, 4000, 8000} {
			add, remove := test(n)
			add, remove = add/time.Duration(n), remove/time.Duration(n)
			fmt.Printf("%s: %d nodes: %v to add one, %v to remove one\n", name, n, add, remove)
			if n == 250 {
				least = max(remove, time.Microsecond)
			}
			if remove > 20*least {
				fmt.Printf("FAIL: %s: %d times as long as with 250 nodes\n", name, remove/least)
				failed = true
				break
			}
		}
	}
	try("token.FileSet", func(n int) (add, remove time.Duration) {
		start := time.Now()
		fset := token.NewFileSet()
		var files []*token.File
		for i := range n {
			files = append(files, fset.AddFile("f", -1, (i+1)*10))
		}
		add = time.Since(start)
		start = time.Now()
		for _, f := range files {
			fset.RemoveFile(f)
		}
		return add, time.Since(start)
	})
	try("tree", func(n int) (add, remove time.Duration) {
		start := time.Now()
		root := build(nil, 0, n)
		add = time.Since(start)
		start = time.Now()
		for root != nil {
			first(&root)
		}
		return add, time.Since(start)
	})
	try("list", func(n int) (add, remove time.Duration) {
		start := time.Now()
		var root list
		root.next, root.prev = &root, &root
		for i := range n {
			e := &list{v: i, prev: root.prev, next: &root}
			e.prev.next, e.next.prev = e, e
		}
		add = time.Since(start)
		start = time.Now()
		for root.next != &root {
			e := root.next
			e.prev.next, e.next.prev = e.next, e.prev
			e.next, e.prev = nil, nil
		}
		return add, time.Since(start)
	})
	if failed {
		os.Exit(1)
	}
}
