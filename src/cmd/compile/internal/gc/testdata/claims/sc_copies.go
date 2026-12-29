// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Sc_copies copies arrays of the frame and uses only the copies after that. The claims of
// an array may end when it has been copied, so the copy needs claims of its own. The
// variables whose addresses are in the arrays are in the heap: escape analysis moves each
// one there whose address copy or append can copy.
package main

import (
	"fmt"
	"os"
)

type item struct {
	a, b int
	next *item
}

type holder struct {
	p, q *item
	pad  [4]int
}

type deep struct {
	h    *holder
	list []*holder
	e    any
}

var (
	serial, bad int
	sink        [64]*item
)

//go:noinline
func newItem() *item {
	serial++
	return &item{a: serial, b: ^serial}
}

// churn takes the memory of objects that have been freed.
//
//go:noinline
func churn() {
	for i := range sink {
		sink[i] = newItem()
	}
}

//go:noinline
func check(what string, items ...*item) {
	for i, p := range items {
		if p == nil || p.a <= 0 || p.a != ^p.b {
			bad++
			fmt.Printf("FAIL: %s: item %d is dead\n", what, i)
		}
	}
}

//go:noinline
func look(what string, list []*holder) {
	for _, h := range list {
		check(what, h.p, h.q)
	}
}

//go:noinline
func lookDeep(what string, list []deep) {
	for i := range list {
		d := &list[i]
		check(what, d.h.p, d.h.q)
		look(what, d.list)
		if h, ok := d.e.(*holder); ok {
			check(what, h.p, h.q)
		}
	}
}

//go:noinline
func lookArray(what string, a *[9]*holder) { look(what, a[:]) }

//go:noinline
func pointers(n int) {
	x := holder{p: newItem(), q: newItem()}
	y := holder{p: newItem(), q: newItem()}
	from := [3]*holder{&x, &y, &x}
	var to [3]*holder
	copy(to[:], from[:n])
	from = [3]*holder{}
	churn()
	look("pointers", to[:n])
}

//go:noinline
func made(n int) {
	x := holder{p: newItem(), q: newItem()}
	y := holder{p: newItem(), q: newItem()}
	from := [3]*holder{&x, &y, &y}
	to := make([]*holder, 3)
	copy(to, from[:])
	churn()
	look("made", to[:n])
}

//go:noinline
func nested(n int) {
	x := holder{p: newItem(), q: newItem()}
	y := holder{p: newItem(), q: newItem()}
	z := holder{p: newItem(), q: newItem()}
	inner := [2]*holder{&y, &z}
	from := [2]deep{{&x, inner[:], &z}, {&y, inner[1:], &x}}
	var to [2]deep
	copy(to[:], from[:n])
	churn()
	lookDeep("nested", to[:n])
}

// again copies twice, and the second array gets the address of a variable after it
// has been copied for the first time.
//
//go:noinline
func again(n int) {
	x := holder{p: newItem(), q: newItem()}
	y := holder{p: newItem(), q: newItem()}
	z := holder{p: newItem(), q: newItem()}
	a := [3]*holder{&x, &x, &x}
	var b, c [3]*holder
	for i := range n {
		copy(b[:], a[:n])
		churn()
		look("again b", b[:n])
		copy(c[:], b[:n])
		b[i%3] = &y
		a[i%3] = &z
		churn()
		look("again c", c[:n])
	}
	churn()
	look("again end", c[:n])
}

// assigned copies whole arrays, which can be a typedmemmove.
//
//go:noinline
func assigned(n int) {
	x := holder{p: newItem(), q: newItem()}
	y := holder{p: newItem(), q: newItem()}
	var from, to [9]*holder
	for i := range from {
		from[i] = &x
		if i >= n {
			from[i] = &y
		}
	}
	p, q := &to, &from
	if n < 0 {
		p, q = q, p
	}
	*p = *q
	churn()
	lookArray("assigned", &to)
}

// appended copies with append, which may put a small result in the frame.
//
//go:noinline
func appended(n int) {
	x := holder{p: newItem(), q: newItem()}
	y := holder{p: newItem(), q: newItem()}
	from := [3]*holder{&x, &y, &x}
	var to []*holder
	for i := range n {
		to = append(to, from[i])
	}
	to = append(to, from[:n]...)
	churn()
	look("appended", to)
}

// items copies pointers to objects in the heap. The copy has claims of its own.
//
//go:noinline
func items(n int) []*item {
	from := [4]*item{newItem(), newItem(), newItem(), newItem()}
	to := make([]*item, n)
	copy(to, from[:])
	churn()
	check("items", to...)
	return append([]*item(nil), to...)
}

func main() {
	for range 200 {
		pointers(3)
		made(3)
		nested(2)
		again(3)
		assigned(4)
		appended(3)
		list := items(4)
		churn()
		check("items returned", list...)
	}
	if bad > 0 {
		os.Exit(1)
	}
	fmt.Println("ok")
}
