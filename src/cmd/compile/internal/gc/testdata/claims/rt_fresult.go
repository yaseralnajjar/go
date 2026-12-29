// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_fresult calls functions with results in memory between the birth of an object with
// paths and the place where others see it.
package main

import "progs/live"

type T struct {
	next *T
	f    func()
	n    int
	a    [3]*int
}

var sink *T

//go:noinline
func many(i int) (a, b, c, d, e, f, g, h, j, k, l, m int) {
	return i, i + 1, i + 2, i + 3, i + 4, i + 5, i + 6, i + 7, i + 8, i + 9, i + 10, i + 11
}

//go:noinline
func array(i int) (a [3]*int) {
	for j := range a {
		a[j] = new(int)
		*a[j] = i + j
	}
	return a
}

//go:noinline
func use(a ...int) (s int) {
	for _, x := range a {
		s += x
	}
	return s
}

//go:noinline
func numbers(i int) int {
	t := new(T)
	a, b, c, d, e, f, g, h, j, k, l, m := many(i)
	sink = t
	t.n = m
	return use(a, b, c, d, e, f, g, h, j, k, l, m)
}

//go:noinline
func pointers(i int) int {
	t := new(T)
	a := array(i)
	sink = t
	t.a = a
	return *a[0] + *a[1] + *a[2]
}

//go:noinline
func fields(i int) {
	t := new(T)
	t.a = array(i)
	sink = t
}

//go:noinline
func passed(i int) {
	t := new(T)
	a := array(i)
	see(t, *a[1])
	see(t, *a[2]-1)
}

//go:noinline
func see(t *T, n int) { sink = t; t.n = n }

func main() {
	live.Main("results in memory", func(i int) {
		live.Check(numbers(i) == 12*i+66, "numbers")
		live.Check(sink.n == i+11, "last number")
		live.Check(pointers(i) == 3*i+3, "pointers")
		live.Churn()
		live.Check(*sink.a[2] == i+2, "pointer in the object")
		fields(i)
		live.Churn()
		live.Check(*sink.a[1] == i+1, "field")
		passed(i)
		live.Check(sink.n == i+1, "argument")
		sink = nil
	})
}
