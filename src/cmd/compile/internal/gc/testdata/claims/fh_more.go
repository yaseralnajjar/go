// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Fh_more has values that leave the function together with the variables that they
// rely on, and arguments on the stack that the call itself changes.
package main

import (
	"fmt"
	"os"
	"runtime"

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
	global *two
	kept   func()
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

//go:noinline
func lastItem(i int) *item {
	var z two
	var x *two
	call(func() { fill(&z, i); x = &z })
	wait()
	return x.q
}

func result(i int) {
	p := lastItem(i)
	wait()
	use(p, i+1)
}

//go:noinline
func lastTwo(i int) two {
	var z two
	var x *two
	call(func() { fill(&z, i); x = &z })
	wait()
	return *x
}

func resultInMemory(i int) {
	t := lastTwo(i)
	wait()
	use(t.p, i)
	use(t.q, i+1)
	wait()
}

//go:noinline
func lastDeferred(i int) (p *item) {
	var z two
	var x *two
	defer func() {
		if recover() != nil {
			p = x.q
		}
	}()
	call(func() { fill(&z, i); x = &z; panic("end") })
	return nil
}

func resultDeferred(i int) {
	p := lastDeferred(i)
	wait()
	use(p, i+1)
}

// replaces overwrites the object from which its argument was copied.
//
//go:noinline
func replaces(t two, i int) {
	*global = two{}
	global = nil
	wait()
	use(t.p, i)
	use(t.q, i+1)
}

func copied(i int) {
	var x two
	fill(&x, i)
	global = &x // x is in the heap
	replaces(x, i)
	wait()
}

func copiedPointer(i int) {
	global = &two{p: newItem(i), q: newItem(i + 1)}
	replaces(*global, i)
	wait()
}

// ends overwrites the variable of the frame from which its argument was copied.
//
//go:noinline
func ends(t two, f func(), i int) {
	f()
	wait()
	use(t.p, i)
	use(t.q, i+1)
}

func copiedVariable(i int) {
	var x two
	fill(&x, i)
	ends(x, func() { x = two{} }, i)
	wait()
}

func (t two) look(i int) { wait(); use(t.p, i); use(t.q, i+1) }

func method(i int) {
	var x two
	fill(&x, i)
	kept = func() { x.n[0]++ }
	kept = nil
	x.look(i)
	wait()
}

func deferred(i int) {
	var x two
	fill(&x, i)
	kept = func() { x.n[0]++ }
	kept = nil
	defer x.look(i)
	wait()
}

func inClosure(i int) {
	var x two
	fill(&x, i)
	call(func() { x.look(i); x = two{}; wait() })
	wait()
}

// twice has the variable two times among the arguments.
//
//go:noinline
func both(s, t two, i int) { s.look(i); t.look(i) }

func twice(i int) {
	var x two
	fill(&x, i)
	kept = func() { x.n[0]++ }
	kept = nil
	both(x, x, i)
	wait()
}

func alive(i int) {
	var z two
	var x *two
	call(func() { fill(&z, i); x = &z })
	p := x.q
	wait()
	use(p, i+1)
	runtime.KeepAlive(x)
	wait()
}

var cases = []struct {
	name string
	f    func(int)
}{
	{"result", result}, {"result in memory", resultInMemory}, {"result deferred", resultDeferred},
	{"copied variable", copiedVariable}, {"in a closure", inClosure}, {"alive", alive}, {"copied pointer", copiedPointer},
	{"copied", copied}, {"method", method}, {"deferred", deferred}, {"twice", twice},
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
	live.Main("fh_more", round)
	if len(failed) > 0 {
		os.Exit(1)
	}
}
