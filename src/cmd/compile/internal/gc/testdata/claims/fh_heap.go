// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Fh_heap passes a variable in the heap by value, on the stack, at its last use.
package main

import (
	"fmt"
	"os"

	"progs/live"
)

type item struct{ a, b int }

type T struct {
	p, q *item
	n    [10]int // too large for registers
}

var (
	name   string // of the case
	failed = map[string]bool{}
	sink   []*item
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
func wait() {
	for range 6 {
		sink = append(sink, &item{-7, -7})
	}
	clear(sink)
	sink = sink[:0]
}

//go:noinline
func take(t T, i int) {
	wait()
	use(t.p, i)
	use(t.q, i+1)
}

func variable(i int) {
	var x T
	x.p, x.q = newItem(i), newItem(i+1)
	kept = func() { x.n[0]++ } // x is in the heap
	kept = nil
	take(x, i)
	wait()
}

func pointer(i int) {
	x := new(T)
	x.p, x.q = newItem(i), newItem(i+1)
	kept = func() { x.n[0]++ }
	kept = nil
	take(*x, i)
	wait()
}

var cases = []struct {
	name string
	f    func(int)
}{{"variable", variable}, {"pointer", pointer}}

func round(i int) {
	for _, c := range cases {
		if name = c.name; len(os.Args) == 1 || os.Args[1] == name {
			c.f(i)
		}
	}
}

func main() {
	live.Main("fh_heap", round)
	if len(failed) > 0 {
		os.Exit(1)
	}
}
