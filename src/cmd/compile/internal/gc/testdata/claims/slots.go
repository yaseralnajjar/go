// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Slots checks values that are loaded from a slot and used after the slot has
// changed.
package main

import "progs/live"

type node struct {
	v    int
	next *node
	in   *int // may refer to v
}

type holder struct{ p, q *node }

var global *node

//go:noinline
func newNode(v int) *node { return &node{v: v} }

// overwrite releases what h.p referred to, unless somebody else has a claim.
//
//go:noinline
func (h *holder) overwrite() {
	h.p = nil
	live.Churn()
}

// useAfterCall uses a loan after a call that overwrites the slot.
func useAfterCall(h *holder) int {
	p := h.p
	h.overwrite()
	return p.v
}

// readAfterClear reads its argument, which the caller has loaded from the slot
// that this function overwrites. Only the call itself uses the value.
//
//go:noinline
func readAfterClear(h *holder, p *node) int {
	h.overwrite()
	return p.v
}

// lastField returns a value that it finds through a pointer whose last use comes
// first.
//
//go:noinline
func lastField(v int) int {
	x := newNode(1)
	x.next = newNode(v)
	n := x.next
	return n.v
}

//go:noinline
func swap(h *holder) { h.p, h.q = h.q, h.p }

//go:noinline
func choose(h *holder, first bool) *node {
	var p *node
	if first {
		p = h.p
	} else {
		p = h.q
	}
	h.overwrite()
	h.q = nil
	live.Churn()
	return p
}

// replaceNext makes the store itself release the object in the slot, which had
// the only claim to the new value.
func replaceNext(h *holder) int {
	h.p = h.p.next
	live.Churn()
	return h.p.v
}

func round(i int) {
	h := &holder{p: newNode(i), q: newNode(i + 1)}
	live.Check(useAfterCall(h) == i, "loan after a call")

	h.p = newNode(i + 2)
	live.Check(readAfterClear(h, h.p) == i+2, "loan as an argument")
	live.Check(lastField(i) == i, "loan from a local object")

	h.p = newNode(i + 3)
	swap(h)
	live.Churn()
	live.Check(h.p.v == i+1 && h.q.v == i+3, "swap")
	live.Check(choose(h, i%2 == 0).v == i+1+i%2*2, "one of two loans")

	h.p = newNode(0)
	h.p.next = newNode(i)
	live.Check(replaceNext(h) == i, "store that releases its source")

	// An object that refers to itself is not a leak.
	s := newNode(i)
	s.in = &s.v
	s.next = s
	global = s
	live.Churn()
	live.Check(*global.in == i, "pointer into the same object")
	global = nil

	// A pointer into an object keeps all of it.
	in := &newNode(i).v
	live.Churn()
	live.Check(*in == i, "interior pointer")
}

func main() { live.Main("slots", round) }
