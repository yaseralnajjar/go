// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Locals checks variables of the frame that live in memory: assignments through
// pointers that may refer to the variable itself, and parameters that change.
package main

import "progs/live"

type item struct{ v int }

// A large value never lives in registers.
type large struct {
	a [2]*item
	n int
}

//go:noinline
func newItem(v int) *item { return &item{v} }

//go:noinline
func newLarge(v int) large { return large{[2]*item{newItem(v), newItem(v + 1)}, v} }

//go:noinline
func (l *large) sum() int { return l.a[0].v + l.a[1].v + l.n }

// largest assigns best to itself whenever the candidate is not larger.
//
//go:noinline
func largest(values ...int) large {
	best := newLarge(0)
	for _, v := range values {
		c := newLarge(v)
		p := &best
		if c.n > p.n {
			p = &c
		}
		best = *p
		live.Churn()
	}
	return best
}

// part assigns a part of what the variable refers to.
//
//go:noinline
func part(v int) int {
	type list struct {
		a    [2]*item
		next *list
	}
	l := list{[2]*item{newItem(1), newItem(2)}, &list{[2]*item{newItem(v), newItem(v)}, nil}}
	l = *l.next
	live.Churn()
	return l.a[0].v + l.a[1].v
}

// overwritten does not use the argument that it gets, only its variable.
//
//go:noinline
func overwritten(p *item, change func(**item)) *item {
	p = nil
	change(&p)
	live.Churn()
	return p
}

// chosen stores p in one of two variables and clears the first one afterwards.
//
//go:noinline
func chosen(second bool, p *item) (x, y large) {
	var a, b large
	q := &a
	if second {
		q = &b
	}
	q.a[0] = p
	a = large{}
	return a, b
}

// again stores in one of two variables, and overwrites it in both.
//
//go:noinline
func again(second bool, v int) int {
	var a, b large
	q := &a
	if second {
		q = &b
	}
	q.a[0] = newItem(v)
	a.a[0] = newItem(1)
	b.a[0] = newItem(2)
	live.Churn()
	return a.a[0].v + b.a[0].v
}

func round(i int) {
	l := largest(i%3, 5, 2, 7, 1)
	live.Churn()
	live.Check(l.sum() == 7+8+7, "assignment that may be one to itself")
	live.Check(part(i) == 2*i, "assignment of a part")

	p := newItem(i)
	q := overwritten(p, func(q **item) {
		live.Check(*q == nil, "overwritten parameter")
		*q = p
	})
	live.Churn()
	live.Check(q == p && p.v == i, "parameter that is only overwritten")

	x, y := chosen(i%2 == 1, p)
	live.Churn()
	live.Check(x == large{} && (y.a[0] == p) == (i%2 == 1), "variable that is cleared after a store")
	live.Check(p.v == i, "stored object")
	live.Check(again(i%2 == 1, i) == 3, "variables that are overwritten")
}

func main() { live.Main("locals", round) }
