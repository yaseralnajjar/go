// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Lk_panic counts what stays behind for each kind of frame that a panic or
// runtime.Goexit unwinds.
package main

import (
	"fmt"
	"runtime"

	"progs/live"
	"progs/lk_graph"
)

type item struct {
	v    int
	next *item
}

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func use(p *item) int { return p.v }

//go:noinline
func fail(v int) {
	if v >= 0 {
		panic("stop")
	}
}

// protect has the deferred call, but no claims.
//
//go:noinline
func protect(f func(int), v int) {
	defer func() { recover() }()
	f(v)
}

// The frame with the deferred call has a claim that it needs after the call.
//
//go:noinline
func own(v int) {
	defer func() { recover() }()
	p := newItem(v)
	fail(v)
	use(p)
}

// The deferred function uses p, so p is in memory.
//
//go:noinline
func captured(v int) {
	var p *item
	defer func() { recover(); use(p) }()
	p = newItem(v)
	fail(v)
}

//go:noinline
func result(v int) (p *item) {
	defer func() { recover() }()
	p = newItem(v)
	fail(v)
	return p
}

//go:noinline
func middle(v int) {
	p := newItem(v)
	fail(v)
	use(p)
}

//go:noinline
func outer(v int) {
	p := newItem(v)
	middle(v)
	use(p)
}

// The caller has a claim on the argument, and the callee has a loan.
//
//go:noinline
func argument(v int) { failWith(newItem(v), v) }

//go:noinline
func failWith(p *item, v int) {
	fail(v)
	use(p)
}

// The variable is in memory.
//
//go:noinline
func variable(v int) {
	p := newItem(v)
	replace(&p, v)
	fail(v)
	use(p)
}

//go:noinline
func replace(p **item, v int) { *p = newItem(v) }

//go:noinline
func aggregate(v int) {
	a := [2]*item{newItem(v), newItem(v)}
	fail(v)
	use(a[v&1])
}

//go:noinline
func slice(v int) {
	s := []*item{newItem(v)}
	fail(len(s))
	use(s[0])
}

// Faults that are not at a call.

//go:noinline
func bounds(v int) {
	p := newItem(v)
	use(p)
	var a [2]int
	a[(v&1)+2*use(p)+2]++
	use(p)
}

//go:noinline
func null(v int) {
	p := newItem(v)
	var q *item
	if v < 0 {
		q = p
	}
	p.v = q.v
	use(p)
}

//go:noinline
func divide(v int) {
	p := newItem(0)
	p.v = v / p.v
	use(p)
}

// A deferred call in a frame that the panic goes through.
//
//go:noinline
func through(v int) {
	p := newItem(v)
	defer use(p)
	q := newItem(v)
	fail(v)
	use(q)
}

//go:noinline
func again(v int) {
	defer func() { recover() }()
	defer func() {
		p := newItem(v)
		fail(v)
		use(p)
	}()
	p := newItem(v)
	fail(v)
	use(p)
}

//go:noinline
func value(v int) { panic(newItem(v)) }

func goexit(f func(int)) func(int) {
	return func(v int) {
		done := make(chan bool)
		go func() {
			defer close(done)
			f(v)
		}()
		<-done
	}
}

//go:noinline
func exit(v int) {
	p := newItem(v)
	if v >= 0 {
		runtime.Goexit()
	}
	use(p)
}

var cases = []struct {
	name string
	f    func(int)
}{
	{"nothing", func(v int) { protect(fail, v) }},
	{"frame with the deferred call", own},
	{"variable of the deferred function", captured},
	{"result", func(v int) { result(v) }},
	{"frame in the middle", func(v int) { protect(middle, v) }},
	{"two frames in the middle", func(v int) { protect(outer, v) }},
	{"argument", func(v int) { protect(argument, v) }},
	{"variable in memory", func(v int) { protect(variable, v) }},
	{"array", func(v int) { protect(aggregate, v) }},
	{"slice", func(v int) { protect(slice, v) }},
	{"index", func(v int) { protect(bounds, v) }},
	{"nil", func(v int) { protect(null, v) }},
	{"division", func(v int) { protect(divide, v) }},
	{"deferred call in the middle", func(v int) { protect(through, v) }},
	{"panic in a deferred call", again},
	{"value of the panic", func(v int) { protect(value, v) }},
	{"Goexit, no claims", goexit(func(int) { runtime.Goexit() })},
	{"Goexit", goexit(exit)},
	{"Goexit, two frames", goexit(func(v int) {
		p := newItem(v)
		exit(v)
		use(p)
	})},
}

func main() {
	const n = 100
	for _, c := range cases {
		for v := range n {
			c.f(v)
		}
		before := lk_graph.Live()
		for v := range n {
			c.f(v)
		}
		live.Churn()
		fmt.Printf("%s: %.2f objects\n", c.name, float64(lk_graph.Live()-before)/n)
	}
}
