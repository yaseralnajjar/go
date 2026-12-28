// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Loops checks claims on values that a loop carries from one round to the next.
package main

import "progs/live"

type node struct {
	v    int
	next *node
}

// An element has a size that makes a range loop keep a position instead of an
// index.
type element struct{ a, b, c, d, e int }

type holder struct{ s []element }

//go:noinline
func build(n int) *node {
	var head *node
	for i := range n {
		head = &node{v: i, next: head}
	}
	return head
}

//go:noinline
func reverse(l *node) *node {
	var out *node
	for l != nil {
		next := l.next
		l.next = out
		out, l = l, next
	}
	return out
}

// consume gives up each node as soon as it has been read.
//
//go:noinline
func consume(l *node) (sum int) {
	for ; l != nil; l = l.next {
		sum += l.v
		if l.v%16 == 0 {
			live.Churn()
		}
	}
	return sum
}

// clearInside overwrites the slice that it ranges over.
//
//go:noinline
func clearInside(h *holder) (sum int) {
	for _, e := range h.s {
		h.s = nil
		live.Churn()
		sum += e.a + e.e
	}
	return sum
}

// maximum carries one of many loans through the loop.
//
//go:noinline
func maximum(all []*node) *node {
	var best *node
	for i, n := range all {
		if best == nil || n.v > best.v {
			best = n
		}
		all[i] = nil
	}
	live.Churn()
	return best
}

// find leaves the loop in the middle.
//
//go:noinline
func find(l *node, v int) *node {
outer:
	for {
		switch {
		case l == nil:
			return nil
		case l.v == v:
			break outer
		}
		l = l.next
	}
	return l
}

func round(i int) {
	const n = 64
	live.Check(consume(reverse(build(n))) == n*(n-1)/2, "sum of a list")

	h := &holder{s: make([]element, n)}
	for i := range h.s {
		h.s[i] = element{a: i, e: 1}
	}
	live.Check(clearInside(h) == n*(n-1)/2+n, "range over a slice that goes away")

	all := make([]*node, n)
	for j := range all {
		all[j] = &node{v: (j*7 + i) % n}
	}
	live.Check(maximum(all).v == n-1, "maximum")

	f := find(build(n), 10)
	live.Churn()
	live.Check(consume(f) == 55, "rest of a list")
	live.Check(find(build(n), n) == nil, "nothing found")

	if i%100 == 0 {
		// The end of a long list must not use much stack.
		build(200_000)
	}
}

func main() { live.Main("loops", round) }
