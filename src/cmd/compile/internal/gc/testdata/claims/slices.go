// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Slices checks append, copy and clear for elements with pointers, in the heap
// and in the frame.
package main

import (
	"slices"

	"progs/live"
)

type item struct{ v int }

type stack struct{ s []*item }

//go:noinline
func newItem(v int) *item { return &item{v} }

//go:noinline
func items(n int) []*item {
	var s []*item
	for i := range n {
		s = append(s, newItem(i))
	}
	return s
}

func sum(s []*item) (n int) {
	for _, p := range s {
		if p != nil {
			n += p.v
		}
	}
	return n
}

// push may release the array that the elements come from.
func (s *stack) push(p ...*item) { s.s = append(s.s, p...) }

func (s *stack) pop() *item {
	p := s.s[len(s.s)-1]
	s.s[len(s.s)-1] = nil
	s.s = s.s[:len(s.s)-1]
	return p
}

// local uses a slice whose array may start in the frame.
//
//go:noinline
func local(n int) int {
	var s []*item
	for i := range n {
		s = append(s, newItem(i))
	}
	clear(s[:n/2])
	live.Churn()
	return sum(s)
}

// variable makes a slice of variable length, in the frame if it is short.
//
//go:noinline
func variable(n int) int {
	s := make([]*item, n)
	for i := range s {
		s[i] = newItem(i)
	}
	for i := range s {
		s[i] = newItem(i + 1)
	}
	live.Churn()
	return sum(s)
}

// extend makes elements visible again that still have a claim, in an array in the
// frame.
//
//go:noinline
func extend(n int) int {
	var a [8]*item
	for i := range a {
		a[i] = newItem(i)
	}
	s := append(a[:4], make([]*item, n)...)
	live.Churn()
	return sum(s) + sum(a[:])
}

func round(i int) {
	live.Check(extend(0) == 6+28 && extend(2) == 6+28-4-5 && extend(10) == 6+28, "append of zero elements")

	s := items(20)
	live.Churn()
	live.Check(sum(s) == 190, "append")

	s = append(s, s...)
	live.Churn()
	live.Check(sum(s) == 380 && len(s) == 40, "append a slice to itself")

	copy(s[1:], s[:20]) // forward and backward overlap
	live.Churn()
	live.Check(s[0].v == 0 && s[1].v == 0 && s[20].v == 19, "copy up")
	copy(s, s[1:21])
	live.Churn()
	live.Check(s[0].v == 0 && s[19].v == 19 && s[20].v == 19, "copy down")

	s = slices.Delete(s, 5, 30)
	s = slices.Insert(s, 3, newItem(100), newItem(200))
	live.Churn()
	live.Check(len(s) == 17 && s[3].v == 100 && s[4].v == 200 && s[5].v == 3, "delete and insert")

	// The array lives as long as one part of it is in use.
	tail := s[len(s)-1:]
	first := s[0]
	s = nil
	live.Churn()
	live.Check(tail[0].v == 19 && first.v == 0, "part of an array")

	// Elements beyond the length keep their claim until they are overwritten.
	t := items(8)
	u := t[:0]
	for _, p := range t {
		if p.v%2 == 1 {
			u = append(u, p)
		}
	}
	live.Churn()
	live.Check(sum(u) == 16 && sum(t) == 16+4+5+6+7, "filter in place")

	st := &stack{}
	for j := range 10 {
		st.push(newItem(j), newItem(-j))
	}
	st.push(st.s...)
	p := st.pop()
	st.push(st.pop(), p)
	live.Churn()
	live.Check(st.pop().v == -9 && st.pop().v == 9 && sum(st.s) == 0, "push and pop")

	live.Check(local(3) == 3 && local(40) == 780-190, "array in the frame")
	live.Check(variable(2) == 3 && variable(3) == 6 && variable(100) == 5050, "make of variable size")

	grid := make([][]*item, 3)
	for j := range grid {
		grid[j] = items(j + 1)
	}
	grid[0], grid[2] = grid[2], grid[0]
	grid = grid[:1:1]
	live.Churn()
	live.Check(sum(grid[0]) == 3, "slice of slices")

	a := [3]*item(items(3))
	b := (*[2]*item)(items(2))
	live.Churn()
	live.Check(a[2].v == 2 && b[1].v == 1, "slice to array")
	live.Check(slices.IndexFunc(items(i%7+1), func(p *item) bool { return p.v == i%7 }) == i%7, "index")
}

func main() { live.Main("slices", round) }
