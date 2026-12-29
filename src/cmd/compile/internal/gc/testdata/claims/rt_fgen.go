// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_fgen makes the same trees with a generic type and with an ordinary one, with and
// without a function in each node, and checks that no members stay behind.
package main

import (
	"fmt"
	_ "unsafe" // for linkname

	"progs/live"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type tree[K comparable, V any] struct {
	left, right, up *tree[K, V]
	key             K
	value           V
	f               func(*tree[K, V]) V
}

func trees[K comparable, V any](k K, v V, depth int, fn bool) *tree[K, V] {
	t := &tree[K, V]{key: k, value: v}
	if depth > 0 {
		t.left, t.right = trees(k, v, depth-1, fn), trees(k, v, depth-1, fn)
		t.left.up, t.right.up = t, t
	}
	if fn {
		t.f = func(u *tree[K, V]) V {
			if u == nil {
				return t.value
			}
			return u.value
		}
	}
	return t
}

type plain struct {
	left, right, up *plain
	key             int
	value           string
	f               func(*plain) string
}

func plains(k int, v string, depth int, fn bool) *plain {
	t := &plain{key: k, value: v}
	if depth > 0 {
		t.left, t.right = plains(k, v, depth-1, fn), plains(k, v, depth-1, fn)
		t.left.up, t.right.up = t, t
	}
	if fn {
		t.f = func(u *plain) string {
			if u == nil {
				return t.value
			}
			return u.value
		}
	}
	return t
}

func count(name string, depth int, f func()) {
	before, _ := check()
	for range 100 {
		f()
	}
	after, fault := check()
	fmt.Printf("%-22s depth %d: %d members of %d stay %s\n", name, depth, after-before, 100*(2<<depth-1), fault)
	live.Check(after-before < 50 && fault == "", name)
}

func main() {
	for depth := range 6 {
		for _, fn := range []bool{false, true} {
			with := ""
			if fn {
				with = " with functions"
			}
			count("generic"+with, depth, func() { trees(1, "v", depth, fn) })
			count("plain"+with, depth, func() { plains(1, "v", depth, fn) })
		}
	}
	for _, depth := range []int{2, 4} {
		count("plain, crossed", depth, func() {
			t := plains(1, "v", depth, false)
			u := t.left.right
			t.left, t.right.up = nil, u
		})
		count("plain, cut", depth, func() {
			t := plains(1, "v", depth, false)
			t.left = nil
		})
	}
	fmt.Println("ok")
}
