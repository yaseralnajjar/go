// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_queues takes elements from the front of slices and appends them to the
// same slices, and moves arrays that have more words than the compiler follows
// one by one.
package main

import "progs/live"

type item struct {
	v    int
	next *item
}

type queue struct {
	l []*item
	s []string
}

type large [100]*item

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func items(v, n int) []*item {
	l := make([]*item, n)
	for i := range l {
		l[i] = newItem(v + i)
	}
	return l
}

//go:noinline
func parameter(s []*item, n int) []*item {
	for range n {
		p := s[0]
		s = append(s[1:], p)
	}
	return s
}

//go:noinline
func (q *queue) field(n int) {
	for range n {
		p := q.l[0]
		q.l = q.l[1:]
		q.l = append(q.l, p)
	}
}

// clipped copies the slice for each element.
//
//go:noinline
func clipped(s []*item, n int) []*item {
	for i := range n {
		p, q := s[0], s[1]
		s = append(s[2:len(s):len(s)], q, p)
		if i&1 == 0 {
			s = append([]*item(nil), s...)
		}
	}
	return s
}

//go:noinline
func several(s []*item, v int) (a, b *item, t []*item) {
	a, s = s[0], s[1:]
	b, s = s[len(s)-1], s[:len(s)-1]
	t = append(s[:0:0], a, b)
	s = nil
	return b, a, t
}

func check(s []*item, v, n, k int) {
	live.Churn()
	live.Check(len(s) == n, "length")
	for i, p := range s {
		live.Check(p.v == v+(i+k)%n, "element")
	}
}

//go:noinline
func fill(x *large, v, k int) {
	for i := range x {
		if i%k == 0 {
			x[i] = newItem(v + i)
		}
	}
}

//go:noinline
func change(x large, v, i int) (large, *item) {
	y := x
	p := x[i]
	x[i] = newItem(v)
	x[i], x[i+1] = x[i+1], x[i]
	y[0] = nil
	live.Churn()
	x = y
	return x, p
}

func arrays(v int) {
	var x large
	fill(&x, v, 3)
	c := make(chan large, 1)
	c <- x
	y, p := change(x, v, 30)
	x = large{}
	live.Churn()
	z := <-c
	live.Check(p.v == v+30 && y[0] == nil && y[99].v == v+99 && y[30] == p && z == *(&z), "array")
	for i, p := range z {
		live.Check((p == nil) == (i%3 != 0) && (p == nil || p.v == v+i), "element of an array")
	}
	m := map[int]large{1: z}
	z[0], z = nil, m[1]
	delete(m, 1)
	live.Churn()
	live.Check(z[0].v == v && z[66].v == v+66, "array in a map")
}

func round(i int) {
	for n := range 9 {
		check(parameter(items(i, 3), n), i, 3, n)
		q := queue{l: items(i, 4)}
		q.field(n)
		check(q.l, i, 4, n)
	}
	s := clipped(items(i, 4), 1)
	live.Churn()
	live.Check(s[0].v == i+2 && s[2].v == i+1 && s[3].v == i, "clipped slice")
	s = clipped(items(i, 4), 6)
	live.Churn()
	sum := 0
	for _, p := range s {
		sum += p.v - i
	}
	live.Check(len(s) == 4 && sum == 6, "clipped slice")
	a, b, t := several(items(i, 5), i)
	live.Churn()
	live.Check(a.v == i+4 && b.v == i && t[0] == b && t[1] == a, "several")
	arrays(i)
}

func main() { live.Main("rv_queues", round) }
