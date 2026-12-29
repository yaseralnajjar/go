// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Holders has variables of the frame that hold the address of others, or of
// themselves. A call has stored it there, so the function itself does not show that
// the other variable is still in use.
package main

import (
	"fmt"
	"os"

	"progs/live"
)

type item struct{ a, b int }

type two struct {
	p, q *item
	next *two
	n    [20]int // too large for registers
}

var (
	name   string // of the case
	failed = map[string]bool{}
	sink   []*item
	number int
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
func fill(t *two, i int) { t.p, t.q = newItem(i), newItem(i+1) }

//go:noinline
func call(f func()) { f() }

// wait stands for an operation that takes any time. It uses the memory of dead items
// again.
//
//go:noinline
func wait() {
	for range 6 {
		sink = append(sink, &item{-7, -7})
	}
	clear(sink)
	sink = sink[:0]
}

func closure(i int) {
	var z two
	var x *two
	call(func() { fill(&z, i); x = &z })
	wait()
	use(x.q, i+1)
	wait()
}

func parameter(i int) { setsParameter(nil, i) }

//go:noinline
func setsParameter(x *two, i int) {
	var z two
	call(func() { fill(&z, i); x = &z })
	wait()
	use(x.q, i+1)
	wait()
}

func nested(i int) {
	var z two
	var x struct {
		t *two
		n [9]int
	}
	var p **item
	call(func() {
		fill(&z, i)
		call(func() { x.t = &z; p = &x.t.q })
	})
	wait()
	use(*p, i+1)
	use(x.t.p, i)
	wait()
}

// passed has a function that stores its argument, and is called by another one.
func passed(i int) {
	var z two
	var x *two
	set := func(t *two) {
		defer wait() // so that it is not inlined
		x = t
	}
	func() {
		defer wait()
		fill(&z, i)
		set(&z)
	}()
	wait()
	use(x.q, i+1)
	wait()
}

// moved has an address that goes from one variable to the next.
func moved(i int) {
	var x two
	var p, q *two
	fill(&x, i)
	call(func() { p = &x })
	wait()
	call(func() { q = p })
	p = nil
	wait()
	use(q.q, i+1)
	wait()
}

func slice(i int) {
	var x, y two
	var a [3]*two
	var s []*two
	call(func() {
		fill(&x, i)
		fill(&y, i+2)
		a[0], a[1] = &x, &y
	})
	wait()
	call(func() { s = a[:2] })
	wait()
	use(s[1].q, i+3)
	use(s[0].q, i+1)
	wait()
}

func interior(i int) {
	var x struct {
		n [9]int
		a [4]*item
	}
	var p **item
	call(func() {
		for k := range x.a {
			x.a[k] = newItem(i + k)
		}
		p = &x.a[i&3]
	})
	wait()
	use(*p, i+i&3)
	wait()
}

type functions struct {
	get func() *item
	n   [9]int
}

//go:noinline
func (f *functions) run() *item { wait(); return f.get() }

// method calls a function that is in a variable, to which a method gets the address.
func method(i int) {
	var x, y two
	var cur *two
	var f functions
	fill(&x, i)
	fill(&y, i+2)
	f.get = func() *item { return cur.q }
	call(func() { cur = &x })
	wait()
	use(f.run(), i+1)
	call(func() { cur = &y })
	wait()
	use(f.run(), i+3)
	wait()
}

func itself(i int) {
	var x two
	fill(&x, i)
	x.next = &x
	wait()
	p := x.next
	wait()
	use(p.q, i+1)
	wait()
}

func itselfByClosure(i int) {
	var x two
	call(func() { fill(&x, i); x.next = &x })
	wait()
	p := x.next
	wait()
	use(p.q, i+1)
	wait()
}

//go:noinline
func four(yield func(int) bool) {
	for k := range 4 {
		wait()
		if !yield(k) {
			return
		}
	}
}

// The body of a loop over a function is a closure.

func best(i int) {
	var x, y two
	var best *two
	fill(&x, i)
	fill(&y, i+2)
	for k := range four {
		if k == 2 {
			best = &y
		} else if best == nil {
			best = &x
		}
	}
	wait()
	use(best.p, i+2)
	use(best.q, i+3)
	wait()
}

func inside(i int) {
	var x, y two
	var last **item
outer:
	for k := range four {
		fill(&x, i+k)
		for j := range four {
			fill(&y, i+k+j)
			last = &y.q
			if j == 1 {
				if k == 2 {
					break outer
				}
				continue outer
			}
		}
	}
	wait()
	use(*last, i+4)
	use(x.p, i+2)
	wait()
}

func previous(i int) {
	var x, y two
	cur := &x
	for k := range four {
		p := cur.p
		if cur = &x; k&1 == 1 {
			cur = &y
		}
		*cur = two{p: newItem(i + k), q: p}
	}
	wait()
	use(cur.p, i+3)
	use(cur.q, i+2)
	wait()
}

//go:noinline
func ten(a, b, c, d, e, f, g, h, j, k *two, i int) { fill(a, i); fill(k, i) }

// many has more variables than the compiler follows one by one. The map is one of the
// first, and its iterator one of the last.
func many(i int) {
	m := map[int]*item{1: newItem(i + 1), 2: newItem(i + 2), 3: newItem(i + 3)}
	var a0, a1, a2, a3, a4, a5, a6, a7, a8, a9 two
	var b0, b1, b2, b3, b4, b5, b6, b7, b8, b9 two
	var c0, c1, c2, c3, c4, c5, c6, c7, c8, c9 two
	var d0, d1, d2, d3, d4, d5, d6, d7, d8, d9 two
	var e0, e1, e2, e3, e4, e5, e6, e7, e8, e9 two
	var f0, f1, f2, f3, f4, f5, f6, f7, f8, f9 two
	var g0, g1, g2, g3, g4, g5, g6, g7, g8, g9 two
	ten(&a0, &a1, &a2, &a3, &a4, &a5, &a6, &a7, &a8, &a9, i)
	ten(&b0, &b1, &b2, &b3, &b4, &b5, &b6, &b7, &b8, &b9, i)
	ten(&c0, &c1, &c2, &c3, &c4, &c5, &c6, &c7, &c8, &c9, i)
	ten(&d0, &d1, &d2, &d3, &d4, &d5, &d6, &d7, &d8, &d9, i)
	ten(&e0, &e1, &e2, &e3, &e4, &e5, &e6, &e7, &e8, &e9, i)
	ten(&f0, &f1, &f2, &f3, &f4, &f5, &f6, &f7, &f8, &f9, i)
	ten(&g0, &g1, &g2, &g3, &g4, &g5, &g6, &g7, &g8, &g9, i)
	n := 0
	for k, p := range m {
		wait()
		use(p, i+k)
		n++
	}
	check(n == 3, "number of entries")
	wait()
}

var cases = []struct {
	name string
	f    func(int)
}{
	{"closure", closure}, {"parameter", parameter}, {"nested", nested}, {"passed", passed}, {"moved", moved},
	{"slice", slice}, {"interior", interior}, {"method", method},
	{"itself", itself}, {"itself by closure", itselfByClosure},
	{"best", best}, {"inside", inside}, {"previous", previous}, {"many", many},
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
	live.Main("holders", round)
	if len(failed) > 0 {
		os.Exit(1)
	}
}
