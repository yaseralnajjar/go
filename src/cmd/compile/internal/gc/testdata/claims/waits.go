// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Waits checks that a function that goes on for a long time does not keep what it has
// used for the last time, although it was in variables of its frame.
package main

import (
	"errors"
	"weak"

	"progs/live"
)

type item struct {
	a, b int
	next *item
}

type two struct {
	p, q *item
	n    [20]int // too large for registers
}

//go:noinline
func newItem(a int) *item { return &item{a: a, b: ^a} }

//go:noinline
func use(p *item, a int) { live.Check(p.a == a && p.b == ^a, "wrong item") }

// wait stands for an operation that takes any time.
//
//go:noinline
func wait() {}

// dead checks that the object of w is dead while the caller goes on.
//
//go:noinline
func dead(w weak.Pointer[item], what string) {
	wait()
	live.Check(w.Value() == nil, what)
}

//go:noinline
func alive(w weak.Pointer[item], what string) {
	wait()
	live.Check(w.Value() != nil, what)
}

// receive is a worker that waits for the next job.
func receive(i int) {
	c := make(chan *item, 1)
	for k := range 3 {
		c <- newItem(i + k)
		p := <-c
		use(p, i+k)
		w := weak.Make(p)
		dead(w, "last value of a receive")
	}
	c <- newItem(i)
	p, ok := <-c
	live.Check(ok, "receive")
	w := weak.Make(p)
	alive(w, "value of a receive")
	use(p, i)
	dead(w, "value of a receive with two results")
}

func ranges(i int) {
	c, last := make(chan *item, 3), weak.Pointer[item]{}
	for k := range 3 {
		c <- newItem(i + k)
	}
	close(c)
	k := 0
	for p := range c {
		live.Check(last.Value() == nil, "value of the last round")
		use(p, i+k)
		last = weak.Make(p)
		k++
	}
	dead(last, "last value of a range")
}

func selects(i int) {
	c, d := make(chan *item, 1), make(chan two, 1)
	var last weak.Pointer[item]
	for k := range 4 {
		if k%2 == 0 {
			c <- newItem(i + k)
		} else {
			d <- two{p: newItem(i + k)}
		}
		dead(last, "last value of a select")
		select {
		case p := <-c:
			use(p, i+k)
			last = weak.Make(p)
		case t, ok := <-d:
			live.Check(ok, "select")
			use(t.p, i+k)
			last = weak.Make(t.p)
		}
	}
	dead(last, "value of a select")
}

// slices has arrays of slices in the frame.
func slices(i int) {
	s := make([]*item, 4)
	for k := range s {
		s[k] = newItem(i + k)
	}
	w := weak.Make(s[i&3])
	alive(w, "element")
	use(s[i&3], i+i&3)
	s = nil
	dead(w, "element of a slice in the frame")

	var list []*item
	list = append(list, newItem(i))
	w = weak.Make(list[0])
	alive(w, "appended")
	list = append(list, newItem(i+1), newItem(i+2))
	use(list[0], i)
	use(list[2], i+2)
	list = nil
	dead(w, "element of a slice that has grown")
}

//go:noinline
func fill(t *two, i int) *two {
	t.p, t.q = newItem(i), newItem(i+1)
	return t
}

// addresses passes the address of variables to functions, and gets it back.
func addresses(i int) {
	var t two
	u := fill(&t, i)
	w, v := weak.Make(t.p), weak.Make(t.q)
	use(t.p, i)
	alive(w, "field")
	alive(v, "field through a pointer that a function returns")
	use(u.q, i+1)
	dead(w, "field of a variable")
	dead(v, "other field of a variable")
}

// loans uses pointers that were loaded from a variable after the variable itself.
func loans(i int) {
	t := two{p: newItem(i)}
	t.p.next = newItem(i + 1)
	fill(&t, i+2)
	t.q.next = newItem(i + 4)
	p := t.q.next
	w, v := weak.Make(p), weak.Make(t.q)
	alive(w, "loaded")
	use(p, i+4)
	dead(w, "loaded from an object of a variable")
	dead(v, "object of a variable")
}

// inner has a variable with addresses of others.
func inner(i int) {
	var x, y two
	fill(&x, i)
	fill(&y, i+2)
	a := [...]*two{&x, &y}
	w, v := weak.Make(x.q), weak.Make(y.q)
	alive(w, "through another variable")
	use(a[i&1].q, i+2*(i&1)+1)
	dead(w, "through the first address")
	dead(v, "through the second address")
}

type object interface{ get() *item }

func (t *two) get() *item { return t.q }

// closures uses variables through functions.
func closures(i int) {
	x := two{p: newItem(i)}
	w := weak.Make(x.p)
	f := func() { use(x.p, i); x.p = newItem(i + 1) }
	call(f)
	dead(w, "old value of a captured variable")
	w = weak.Make(x.p)
	alive(w, "captured variable")
	use(x.p, i+1)
	dead(w, "captured variable at the end")

	var y two
	fill(&y, i)
	w = weak.Make(y.q)
	var o object = &y
	alive(w, "through an interface")
	use(get(o), i+1)
	dead(w, "through an interface at the end")
}

//go:noinline
func call(f func()) { f() }

//go:noinline
func get(o object) *item { return o.get() }

// branches has ends on some ways only.
func branches(i int) {
	for k := range 4 {
		var t two
		fill(&t, i)
		w := weak.Make(t.p)
		if k&1 == 0 {
			if k&2 == 0 {
				use(t.p, i)
			}
			dead(w, "in a branch")
		} else {
			alive(w, "in the other branch")
			for j := range 3 {
				use(t.p, i)
				if j+k == 2 {
					dead(w, "after a break")
					break
				}
				alive(w, "in a loop")
			}
			wait()
		}
		dead(w, "after branches")
	}
}

// kept goes on to use a value from an earlier round, after the variable has another.
func kept(i int) {
	c := make(chan *item, 1)
	var first *item
	var w, v weak.Pointer[item]
	for k := range 4 {
		c <- newItem(i + k)
		p := <-c
		if k == 1 {
			first, w = p, weak.Make(p)
		}
		v = weak.Make(p)
	}
	alive(w, "value of an earlier round")
	dead(v, "value of the last round")
	use(first, i+1)
	dead(w, "value of an earlier round at the end")
}

var errEnd = errors.New("end")

// recovers uses variables after a panic, and leaves others behind.
func recovers(i int) {
	func() {
		var t two
		defer func() {
			live.Check(recover() == errEnd, "recover")
			use(t.q, i+1)
		}()
		fill(&t, i)
		var u two
		fill(&u, i+2)
		w := weak.Make(u.p)
		use(u.q, i+3)
		dead(w, "before a panic")
		var x two
		fill(&x, i+4)
		if x.p.a == i+4 {
			panic(errEnd)
		}
		use(x.q, 0)
	}()
}

func round(i int) {
	receive(i)
	ranges(i)
	selects(i)
	slices(i)
	addresses(i)
	loans(i)
	inner(i)
	closures(i)
	branches(i)
	kept(i)
	recovers(i)
}

func main() { live.Main("waits", round) }
