// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Closures checks function values: captured variables, method values, and
// ranges over functions.
package main

import (
	"iter"

	"progs/live"
)

type item struct{ v int }

func (p *item) get() int   { return p.v }
func (p item) copied() int { return p.v }

type holder struct {
	f func() int
	p *item
}

//go:noinline
func newItem(v int) *item { return &item{v} }

// byValue captures a variable that never changes.
//
//go:noinline
func byValue(v int) func() int {
	p := newItem(v)
	return func() int { return p.v }
}

// byReference captures a variable that changes afterwards.
//
//go:noinline
func byReference(v int) (set func(*item), get func() int) {
	p := newItem(v)
	return func(q *item) { p = q }, func() int { return p.v }
}

// callAndDrop calls a function that removes itself from the slot in which the
// caller has found it.
//
//go:noinline
func callAndDrop(h *holder) int { return h.f() }

func (h *holder) register(v int) {
	p := newItem(v)
	h.f = func() int {
		h.f = nil // also cuts the cycle between h and the closure
		live.Churn()
		return p.v
	}
}

func all(s []*item) iter.Seq2[int, *item] {
	return func(yield func(int, *item) bool) {
		for i, p := range s {
			if !yield(i, p) {
				return
			}
		}
	}
}

//go:noinline
func search(s []*item, v int) *item {
	for i, p := range all(s) {
		s[i] = nil
		live.Churn()
		if p.v == v {
			return p
		}
	}
	return nil
}

//go:noinline
func compose(f ...func(int) int) func(int) int {
	return func(v int) int {
		for _, g := range f {
			v = g(v)
		}
		return v
	}
}

func round(i int) {
	f := byValue(i)
	live.Churn()
	live.Check(f() == i, "captured by value")

	set, get := byReference(i)
	set(newItem(i + 1))
	live.Churn()
	live.Check(get() == i+1, "captured by reference")

	h := &holder{p: newItem(i)}
	h.register(i)
	live.Check(callAndDrop(h) == i && h.f == nil, "closure that removes itself")

	m, c := h.p.get, h.p.copied
	h.p = nil
	live.Churn()
	live.Check(m() == i && c() == i, "method values")
	e := (*item).get
	live.Check(e(newItem(i)) == i, "method expression")

	s := []*item{newItem(1), newItem(2), newItem(3)}
	live.Check(search(s, 2).v == 2 && s[1] == nil && s[2].v == 3, "range over a function")
	live.Check(search(s[2:], 9) == nil, "range to the end")

	// A function that refers to itself. Setting the variable to nil cuts the
	// cycle.
	var fib func(int) int
	fib = func(n int) int {
		if n < 2 {
			return n
		}
		return fib(n-1) + fib(n-2)
	}
	n := fib(10)
	fib = nil
	live.Check(n == 55, "recursive closure")

	k := newItem(3)
	g := compose(func(v int) int { return v * k.v }, func(v int) int { return v + k.v })
	k = newItem(2)
	live.Churn()
	live.Check(g(i) == i*2+2, "closures in a closure")
}

func main() { live.Main("closures", round) }
