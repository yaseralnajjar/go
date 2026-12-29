// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Fh_copies copies addresses of variables with reflect.Copy, which has a body, but
// calls a function without one. Escape analysis does not see that copy.
package main

import (
	"fmt"
	"os"
	"reflect"

	"progs/live"
)

type item struct{ a, b int }

type two struct {
	p, q *item
	n    [20]int // too large for registers
}

type views struct {
	dst, src *[3]*two
	n        [9]int
}

type values struct {
	dst, src reflect.Value
	n        [9]int
}

var (
	name   string // of the case
	failed = map[string]bool{}
	sink   []*item
)

//go:noinline
func check(ok bool, what string) {
	if !ok && !failed[name+what] {
		failed[name+what] = true
		fmt.Printf("FAIL: %s: %s\n", name, what)
	}
}

//go:noinline
func newItem(a int) *item { return &item{a, ^a} }

//go:noinline
func use(p *item, a int) { check(p != nil && *p == item{a, ^a}, "wrong item") }

//go:noinline
func fill(t *two, i int) { t.p, t.q = newItem(i), newItem(i+1) }

//go:noinline
func call(f func()) { f() }

//go:noinline
func wait() {
	for range 6 {
		sink = append(sink, &item{-7, -7})
	}
	clear(sink)
	sink = sink[:0]
}

// direct gives the function both addresses.
func direct(i int) {
	var z two
	var x, y [3]*two
	fill(&z, i)
	y[1] = &z
	reflect.Copy(reflect.ValueOf(&x).Elem(), reflect.ValueOf(&y).Elem())
	wait()
	use(x[1].q, i+1)
	wait()
}

func closure(i int) {
	var z two
	var x, y [3]*two
	fill(&z, i)
	y[1] = &z
	call(func() { reflect.Copy(reflect.ValueOf(&x).Elem(), reflect.ValueOf(&y).Elem()) })
	wait()
	use(x[1].q, i+1)
	wait()
}

//go:noinline
func copyViews(v *views) {
	reflect.Copy(reflect.ValueOf(v.dst).Elem(), reflect.ValueOf(v.src).Elem())
}

func pointers(i int) {
	var z two
	var x, y [3]*two
	fill(&z, i)
	y[1] = &z
	v := views{dst: &x, src: &y}
	copyViews(&v)
	wait()
	use(x[1].q, i+1)
	wait()
}

//go:noinline
func copyValues(v *values) { reflect.Copy(v.dst, v.src) }

func inStruct(i int) {
	var z two
	var x, y [3]*two
	fill(&z, i)
	y[1] = &z
	v := values{dst: reflect.ValueOf(&x).Elem(), src: reflect.ValueOf(&y).Elem()}
	copyValues(&v)
	wait()
	use(x[1].q, i+1)
	wait()
}

var cases = []struct {
	name string
	f    func(int)
}{
	{"direct", direct}, {"closure", closure}, {"pointers", pointers}, {"in a struct", inStruct},
}

func round(i int) {
	for _, c := range cases {
		name = c.name
		func() {
			defer func() { check(recover() == nil, "panic") }()
			c.f(i)
		}()
	}
}

func main() {
	live.Main("fh_copies", round)
	if len(failed) > 0 {
		os.Exit(1)
	}
}
