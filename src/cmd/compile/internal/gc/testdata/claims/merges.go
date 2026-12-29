// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Merges has variables that are at times a loan and at times an object with one
// claim, and small structs that methods change through a pointer.
package main

import (
	"progs/live"
)

type item struct {
	v    int
	next *item
}

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func chain(v, n int) *item {
	if n == 0 {
		return nil
	}
	return &item{v, chain(v+1, n-1)}
}

var kept *item

//go:noinline
func loanOrNew(p *item, i int) int {
	if i%2 == 0 {
		p = newItem(i)
	}
	live.Churn()
	return p.v
}

//go:noinline
func threeWays(p *item, i int) int {
	q := p
	switch i % 3 {
	case 0:
		q = newItem(i)
	case 1:
		q = p.next
		p.next = nil
	}
	live.Churn()
	return q.v
}

// inLoop goes round with a loan first, and with new objects then.
//
//go:noinline
func inLoop(p *item, n int) (sum int) {
	for range n {
		live.Churn()
		sum += p.v
		if p.next != nil {
			p = p.next
		} else {
			p = newItem(p.v + 1)
		}
	}
	return sum
}

// swapping exchanges a loan and a claim each time.
//
//go:noinline
func swapping(p *item, n int) int {
	q := newItem(p.v + 1)
	for i := range n {
		p, q = q, p
		if i%3 == 2 {
			q = newItem(q.v)
		}
		live.Churn()
	}
	return p.v - q.v
}

// nested has merges of merges, of which one is stored in the end.
//
//go:noinline
func nested(p *item, i int) *item {
	q := p
	if i&1 != 0 {
		q = newItem(p.v)
	}
	r := q
	if i&2 != 0 {
		r = p.next
	}
	if i&4 != 0 {
		live.Churn()
		r = newItem(r.v)
	}
	if i&8 != 0 {
		kept = r
	}
	live.Churn()
	return q
}

// inner relies on an object that is itself one of two.
//
//go:noinline
func inner(p *item, i int) int {
	if i%2 == 0 {
		p = chain(i, 3)
	}
	q := p.next
	r := q.next
	p.next = newItem(-1)
	live.Churn()
	return q.v + r.v
}

//go:noinline
func untilPanic(p *item, i int) (v int) {
	defer func() {
		recover()
		v += p.v
	}()
	if i%2 == 0 {
		p = newItem(i)
	}
	live.Churn()
	var none *item
	return none.v
}

// A cursor is a struct with a small number of words.
type cursor struct {
	at, before *item
	n          int
	small      int8
	odd        bool
	sum        float64
	any        any
	name       string
}

func (c *cursor) next() bool {
	if c.at == nil {
		return false
	}
	c.before, c.at = c.at, c.at.next
	c.n++
	c.small += 3
	c.odd = !c.odd
	c.sum += float64(c.before.v)
	c.any = c.before
	return true
}

func (c *cursor) reset(p *item) { *c = cursor{at: p, name: c.name} }

//go:noinline
func cursors(p *item) (n int) {
	c := cursor{at: p, name: "c"}
	for c.next() {
		n += c.before.v
	}
	live.Check(c.n == 4 && c.small == 12 && !c.odd && int(c.sum) == n && c.any == any(c.before) && c.name == "c", "cursor")
	c.reset(chain(1, 3))
	for c.next() {
		live.Churn()
		n += c.before.v
	}
	live.Check(c.n == 3 && c.odd && c.name == "c", "cursor")
	return n
}

// consuming gives up the list while the cursor is in it.
//
//go:noinline
func consuming(i int) (n int) {
	list := item{next: chain(i, 4)}
	c := cursor{at: list.next}
	list.next = nil
	for c.next() {
		live.Churn()
		n += c.before.v
	}
	return n
}

// perRound has a new variable each time, which starts with zero.
//
//go:noinline
func perRound(p *item) (n int) {
	for range 3 {
		var c cursor
		live.Check(c.at == nil && c.n == 0, "variable of a loop")
		if n > 0 {
			c.reset(p)
		}
		c.next()
		n += c.n + 1
	}
	return n
}

// A stack has slots that change places.
type stack struct{ a, b, c *item }

func (s *stack) push(p *item) { s.a, s.b, s.c = p, s.a, s.b }
func (s *stack) rotate()      { s.a, s.b, s.c = s.b, s.c, s.a }

//go:noinline
func stacks(p *item, i int) int {
	var s stack
	for j := range 5 {
		if (i+j)%2 == 0 {
			s.push(newItem(j))
		} else {
			s.push(p)
		}
		live.Churn()
	}
	for range i % 5 {
		s.rotate()
		if i%3 == 0 {
			s.b = newItem(s.b.v)
		}
	}
	live.Churn()
	kept = s.c
	return s.a.v + s.b.v + s.c.v
}

// deferred uses the struct after a panic.
//
//go:noinline
func deferred(i int) (n int) {
	c := cursor{at: chain(i, 3)}
	defer func() {
		recover()
		live.Churn()
		n = c.before.v
	}()
	for c.next() {
		if c.n == 2 {
			panic("stop")
		}
	}
	return 0
}

// results are variables that the function goes on with after a panic.
//
//go:noinline
func results(i int) (p, q *item) {
	defer func() { recover() }()
	p = newItem(i)
	q = p
	live.Churn()
	p = newItem(i + 1)
	if i >= 0 {
		panic("stop")
	}
	return nil, nil
}

func round(i int) {
	p := chain(i, 4)
	live.Check(loanOrNew(p, i) == i, "loan or new object")
	live.Check(threeWays(p, i) == i+[3]int{0, 1, 0}[i%3], "three ways")
	p = chain(i, 4)
	live.Check(inLoop(p, 7) == 7*i+21, "loop")
	live.Check(swapping(p, 6) == -1 && swapping(p, 7) == 1, "swapping")
	q := nested(p, i%16)
	live.Churn()
	live.Check(q.v == i && (kept == nil || kept.v == i || kept.v == i+1), "nested")
	kept = nil
	live.Check(inner(chain(i, 3), i) == 2*i+3, "inner")
	live.Check(untilPanic(p, i) == i, "panic")
	live.Check(cursors(p) == 4*i+6+6, "cursor")
	live.Check(consuming(i) == 4*i+6, "list that is given up")
	live.Check(perRound(p) == 1+2+2, "variables of a loop")
	n := stacks(p, i)
	want := 0
	for j := 2; j < 5; j++ {
		if (i+j)%2 == 0 {
			want += j
		} else {
			want += i
		}
	}
	live.Churn()
	live.Check(n == want && kept.v >= 0, "stack")
	kept = nil
	live.Check(deferred(i) == i+1, "struct after a panic")
	r, s := results(i)
	live.Churn()
	live.Check(r.v == i+1 && s.v == i, "results after a panic")
	live.Check(p.v == i && p.next.next.next.v == i+3, "list of the caller")
}

func main() { live.Main("merges", round) }
