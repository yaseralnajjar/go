// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Defers checks deferred calls in functions that return normally.
package main

import (
	"sync"

	"progs/live"
)

type item struct{ v int }

type holder struct {
	mu sync.Mutex
	p  *item
}

//go:noinline
func newItem(v int) *item { return &item{v} }

// take overwrites the slot after the result has been set.
//
//go:noinline
func (h *holder) take() *item {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer func() {
		h.p = nil
		live.Churn()
	}()
	return h.p
}

// change has a result that lives in memory, because a deferred function
// changes it.
//
//go:noinline
func change(v int) (p *item, s []*item) {
	defer func() {
		s = append(s, p)
		p = newItem(p.v + 1)
	}()
	return newItem(v), []*item{newItem(v)}
}

// loop has a number of deferred calls that the compiler does not know.
//
//go:noinline
func loop(n int) (sum int) {
	for i := range n {
		p := newItem(i)
		defer func() { sum += p.v }()
		live.Churn()
	}
	return 1
}

// sometimes defers a call on one path only.
//
//go:noinline
func sometimes(v int, sum *int) *item {
	p := newItem(v)
	if v%2 == 0 {
		q := newItem(v + 1)
		defer func() { *sum += q.v }()
	}
	r := p
	p = nil
	live.Churn()
	return r
}

// overFunc has a deferred call in the body of a range over a function.
//
//go:noinline
func overFunc(n int, sum *int) {
	seq := func(yield func(*item) bool) {
		for i := range n {
			if !yield(newItem(i)) {
				return
			}
		}
	}
	for p := range seq {
		defer func() { *sum += p.v }()
		live.Churn()
	}
}

// arguments are evaluated at the defer statement.
//
//go:noinline
func arguments(h *holder, sum *int) {
	defer func(p *item, s ...*item) { *sum += p.v + s[0].v }(h.p, h.p, nil)
	defer h.p.add(sum)
	h.p = nil
	live.Churn()
}

func (p *item) add(sum *int) { *sum += p.v }

func round(i int) {
	h := &holder{p: newItem(i)}
	p := h.take()
	live.Churn()
	live.Check(p.v == i && h.p == nil, "result before a deferred call")

	p, s := change(i)
	live.Churn()
	live.Check(p.v == i+1 && len(s) == 2 && s[0].v == i && s[1].v == i, "changed results")

	live.Check(loop(12) == 1+66, "deferred calls in a loop")

	sum := 0
	live.Check(sometimes(i, &sum).v == i, "deferred call on one path")
	live.Check(sum == (i+1)*(1-i%2), "deferred call on one path")

	sum = 0
	overFunc(5, &sum)
	live.Check(sum == 10, "deferred calls in a range over a function")

	sum = 0
	h.p = newItem(i)
	arguments(h, &sum)
	live.Check(sum == 3*i, "arguments of a deferred call")
}

func main() { live.Main("defers", round) }
