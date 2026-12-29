// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Resets sets variables of the frame again on ways that do not lead to a return:
// before a panic, and before a select statement that waits for ever. Nothing of the old
// value may be there.
package main

import (
	"fmt"
	"os"
	"weak"

	"progs/live"
)

type item struct{ a, b int }

type two struct {
	p, q *item
	n    [20]int // too large for registers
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
	t.n[3] = 1
}

// isNew checks that t has only one item and nothing else.
//
//go:noinline
func isNew(t *two, i int) {
	use(t.p, i)
	check(t.q == nil, "a pointer of the old value")
	check(t.n[3] == 0, "a number of the old value")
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
func explicit(i int, fail bool) {
	var x two
	fill(&x, i)
	if fail {
		use(x.p, i)
		x = two{p: newItem(i + 7)}
		wait()
		isNew(&x, i+7)
		panic("end")
	}
	use(x.q, i+1)
	wait()
}

// byRuntime ends with a panic of the runtime, after an operation of its own block.
//
//go:noinline
func byRuntime(i int, fail bool) {
	var x two
	var m map[int]int
	fill(&x, i)
	if fail {
		use(x.p, i)
		x = two{p: newItem(i + 7)}
		wait()
		isNew(&x, i+7)
		m[i] = 1
		panic("unreachable")
	}
	use(x.q, i+1)
	wait()
}

// inLoop sets the variable again in the last round.
//
//go:noinline
func inLoop(i int, fail bool) {
	for k := range 4 {
		var x two
		fill(&x, i+k)
		wait()
		use(x.q, i+k+1)
		if k == 3 && fail {
			use(x.p, i+k)
			x = two{p: newItem(i)}
			wait()
			isNew(&x, i)
			panic("end")
		}
		wait()
	}
}

// forever does not end. It sends what it does not need any more.
//
//go:noinline
func forever(i int, ends bool, c chan<- weak.Pointer[item]) {
	var x two
	fill(&x, i)
	if !ends {
		use(x.p, i)
		x = two{p: newItem(i + 7)}
		wait()
		isNew(&x, i+7)
		c <- weak.Make(x.p)
		select {}
	}
	use(x.q, i+1)
	wait()
}

var cases = []struct {
	name string
	f    func(int, bool)
}{{"explicit", explicit}, {"by the runtime", byRuntime}, {"in a loop", inLoop}}

func round(i int) {
	for _, c := range cases {
		name = c.name
		c.f(i, false)
		func() {
			defer func() { check(recover() != nil, "recover") }()
			c.f(i, true)
		}()
	}
}

func main() {
	name = "for ever"
	c := make(chan weak.Pointer[item])
	forever(1, true, nil)
	go forever(1, false, c)
	w := <-c

	live.Main("resets", round) // takes long enough for the goroutine to wait
	name = "for ever"
	check(w.Value() == nil, "the waiting function keeps its last item")
	if len(failed) > 0 {
		os.Exit(1)
	}
}
