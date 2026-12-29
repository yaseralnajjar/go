// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Arguments passes variables of the frame to functions as the last use of them, in
// parts and on the stack, and as an integer that a function returns.
package main

import (
	"fmt"
	"os"
	"unsafe"
	"weak"

	"progs/live"
)

type item struct{ a, b int }

type two struct {
	p, q *item
	n    [20]int // too large for registers
}

type many struct {
	p [6]*item // too many to give them up one by one
	n [20]int
	s string
	e any
}

var (
	name   string // of the case
	failed = map[string]bool{}
	sink   []*item
)

// check goes on after a failure, so that a run shows all cases that fail.
//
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
func fill(t *two, i int) {
	t.p, t.q = newItem(i), newItem(i+1)
	for k := range t.n {
		t.n[k] = k
	}
}

//go:noinline
func fillMany(m *many, i, d int) {
	for k := range m.p {
		m.p[k] = newItem(i + k)
	}
	for k := range m.n {
		m.n[k] = i + k + d
	}
	m.s, m.e = "text", newItem(i)
}

//go:noinline
func wait() {
	for range 6 {
		sink = append(sink, &item{-7, -7})
	}
	clear(sink)
	sink = sink[:0]
}

//go:noinline
func sums(a, b [20]int, i, j int) {
	for k := range a {
		check(a[k] == i+k, "first argument")
		check(b[k] == j+k, "second argument")
	}
}

// numbers passes the parts of its variables that have no pointers.
func numbers(i int) {
	var x, y many
	fillMany(&x, i, 0)
	fillMany(&y, i, 100)
	sums(x.n, y.n, i, i+100)
	wait()
}

//go:noinline
func mix(a [20]int, s string, p *item, b [20]int, e any, t two, c [20]int, i int) {
	for k := range a {
		check(a[k] == i+k && b[k] == i+k+100 && c[k] == i+k+200 && t.n[k] == k, "argument on the stack")
	}
	check(s == "text" && e.(*item).a == i, "argument in registers")
	use(p, i+1)
	wait()
	use(t.p, i)
	use(t.q, i+1)
}

// mixed has arguments in registers and on the stack, with and without pointers.
func mixed(i int) {
	var x, y, z many
	var t two
	fillMany(&x, i, 0)
	fillMany(&y, i, 100)
	fillMany(&z, i, 200)
	fill(&t, i)
	mix(x.n, y.s, y.p[1], y.n, x.e, t, z.n, i)
	wait()
}

//go:noinline
func choose(k int, a, b, c, d, e, f, g, h, i, j *two, p *item) (*two, *item) {
	wait()
	return [...]*two{a, b, c, d, e, f, g, h, i, j}[k], p
}

// address passes an address on the stack, because there are too many arguments for the
// registers. The variable is in use as long as the result is, and no longer.
func address(i int) {
	var x two
	fill(&x, i)
	w := weak.Make(x.q)
	t, p := choose(9, nil, nil, nil, nil, nil, nil, nil, nil, nil, &x, x.q)
	wait()
	use(t.q, i+1)
	use(p, i+1)
	wait()
	check(w.Value() == nil, "the variable stays too long")
}

//go:noinline
func toInteger(p *item) uintptr { return uintptr(unsafe.Pointer(p)) }

// integer makes a pointer of an address that a function returns. Package unsafe allows
// that only for functions of package reflect, but the compiler does not distinguish.
func integer(i int) {
	var x two
	fill(&x, i)
	p := (*item)(unsafe.Pointer(toInteger(x.q)))
	wait()
	use(p, i+1)
	wait()
}

var cases = []struct {
	name string
	f    func(int)
}{{"numbers", numbers}, {"mixed", mixed}, {"address", address}, {"integer", integer}}

func round(i int) {
	for _, c := range cases {
		name = c.name
		c.f(i)
	}
}

func main() {
	live.Main("arguments", round)
	if len(failed) > 0 {
		os.Exit(1)
	}
}
