// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Numbers uses the addresses of objects as numbers, from which nothing makes
// pointers again. So they do not keep the objects.
package main

import (
	"unsafe"

	"progs/live"
)

type node struct {
	a, b, c *node
	v       int
}

var (
	numbers *int
	nonzero int
)

//go:noinline
func fresh(v int) *node { return &node{v: v} }

// sink writes to a global variable, so that its callers cannot rely on loans.
//
//go:noinline
func sink(h uintptr) {
	numbers = nil
	if h != 0 {
		nonzero++
	}
}

// last has the address of the object of the round before. The loop is one
// block.
//
//go:noinline
func last(n int) (sum int) {
	var last uintptr
	for {
		sink(last)
		p := fresh(n)
		live.Churn()
		sum += p.v
		last = uintptr(unsafe.Pointer(p))
		n--
		if n < 0 {
			return sum
		}
	}
}

//go:noinline
func two(n *node) {
	sink(uintptr(unsafe.Pointer(n.a))*31 + uintptr(unsafe.Pointer(n.b)))
}

//go:noinline
func three(n *node, rounds int) {
	a, b, c := n.a, n.b, n.c
	h := uintptr(0)
	for range rounds {
		h = h*31 + uintptr(unsafe.Pointer(a))
		h = h*31 + uintptr(unsafe.Pointer(b))
		h = h*31 + uintptr(unsafe.Pointer(c))
	}
	sink(h)
}

func round(int) {
	nonzero = 0
	live.Check(last(4) == 10, "last")
	live.Check(nonzero == 4, "addresses")
	n := fresh(0)
	n.a, n.b, n.c = fresh(1), fresh(2), fresh(3)
	two(n)
	three(n, 5)
	live.Churn()
	live.Check(n.a.v+n.b.v+n.c.v == 6, "objects")
}

func main() { live.Main("numbers", round) }
