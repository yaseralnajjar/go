// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ry_promote has variables that are structs with few words, in control flow of
// all kinds.
package main

import (
	"math"
	"unsafe"

	"progs/live"
	lib "progs/ry_lib"
)

type node = lib.Node

type words struct {
	a, b *node
	n    int
	k    uint8
	f    float32
	g    float64
	t    bool
	v    any
	s    string
	l    []*node
	p    [2]*node
}

func (w *words) set(a, b *node) { w.a, w.b = a, b }
func (w *words) swap()          { w.a, w.b = w.b, w.a }
func (w *words) step() {
	w.a = w.a.Next
	w.n++
	w.k += 100
	w.f += 0.5
	w.g -= 0.25
	w.t = !w.t
}
func (w *words) clear()        { *w = words{n: w.n} }
func (w *words) box()          { w.v = w.a; w.p[1] = w.a; w.p[0] = w.p[1] }
func (w *words) list(s string) { w.l = []*node{w.a, w.b}; w.s = s }
func (w *words) at(first bool) *node {
	if first {
		return w.a
	}
	return w.b
}

//go:noinline
func kinds(n *node) int {
	var w words
	w.set(n, n.Next)
	w.step()
	w.box()
	w.list("abc")
	w.swap()
	live.Churn()
	r := w.a.V + w.b.V + w.n + int(w.k) + int(w.f*2) + int(w.g*4) + w.v.(*node).V + w.p[0].V + w.l[0].V + len(w.s)
	if w.t {
		r++
	}
	w.clear()
	live.Check(w.a == nil && w.v == nil && w.s == "" && w.l == nil && !w.t && w.f == 0 && w.g == 0 && w.k == 0 && w.p[1] == nil, "clear")
	return r + w.n
}

// gotos enters a loop in two places.
//
//go:noinline
func gotos(i int) (sum int) {
	var w words
	n := 0
	w.set(lib.Chain(i, 6), lib.New(1))
	if i%2 == 0 {
		goto middle
	}
top:
	w.step()
	if n > 3 {
		goto done
	}
middle:
	n++
	w.swap()
	live.Churn()
	if w.a.Next == nil {
		w.swap()
	}
	sum += w.a.V
	goto top
done:
	return sum + w.n
}

//go:noinline
func labels(i int) (sum int) {
	var w words
outer:
	for j := range 4 {
		w.set(lib.New(j), w.a)
		for k := range 3 {
			switch {
			case k == i%3:
				continue outer
			case j == 3:
				break outer
			}
			if (i+j+k)%2 == 0 {
				w.swap()
				if w.a == nil {
					w.a = lib.New(9)
				}
			}
			live.Churn()
			sum += w.a.V
		}
	}
	return sum*10 + w.a.V
}

// zeroes has a variable of a loop that only some rounds set.
//
//go:noinline
func zeroes(i int) (sum int) {
	for j := range 6 {
		var w words
		if (i+j)%2 == 0 {
			w.set(lib.New(j), nil)
			w.n = 1
		}
		live.Churn()
		if w.a != nil {
			sum += w.a.V + w.n
		} else if w.n != 0 {
			sum += 1000
		}
	}
	return sum
}

type header struct {
	data unsafe.Pointer
	len  int
	cap  int
}

type half struct{ lo, hi uint32 }

// unions looks at words in other ways.
//
//go:noinline
func unions(i int) int {
	l := []*node{lib.New(i), lib.New(i + 1)}
	h := *(*header)(unsafe.Pointer(&l))
	live.Churn()
	p := *(*unsafe.Pointer)(unsafe.Add(h.data, 8))
	q := (*node)(p)
	x := uint64(i) << 32
	y := *(*half)(unsafe.Pointer(&x))
	y.lo = 7
	z := *(*uint64)(unsafe.Pointer(&y))
	f := float64(i)
	b := *(*uint64)(unsafe.Pointer(&f))
	var e any = lib.New(i)
	w := (*[2]unsafe.Pointer)(unsafe.Pointer(&e))[1]
	e = nil
	_ = w
	live.Churn()
	return q.V + int(z>>32) + int(uint32(z)) + int(math.Float64frombits(b)) + l[0].V
}

// overlapping writes a part of the words.
//
//go:noinline
func overlapping(i int) int {
	type pair struct {
		a [2]uint32
		p *node
	}
	var x pair
	x.p = lib.New(i)
	x.a[1] = 5
	*(*uint64)(unsafe.Pointer(&x.a)) += 1<<32 + 1
	x.a[0] += uint32(i)
	live.Churn()
	return x.p.V + int(x.a[0]) + int(x.a[1])
}

// named has results that a deferred function changes, and a variable that it
// does not.
//
//go:noinline
func named(i int) (r *node, err any) {
	var w words
	w.set(lib.New(i), lib.New(i+1))
	defer func() {
		err = recover()
		r = r.Next
		live.Churn()
	}()
	r = lib.Chain(i, 3)
	w.swap()
	if i%2 == 0 {
		r = lib.Chain(i+1, 2)
		w.swap()
		panic(w.a)
	}
	return w.a, nil
}

// param changes a parameter that has several words.
//
//go:noinline
func param(w struct{ a, b *node }, i int) int {
	if i%2 == 0 {
		w.a = lib.New(w.b.V)
	}
	w.a, w.b = w.b, w.a
	if i%3 == 0 {
		w.b = nil
	}
	live.Churn()
	if w.b == nil {
		return w.a.V
	}
	return w.a.V + w.b.V
}

// captured has a variable that a closure has too.
//
//go:noinline
func captured(i int) int {
	var w words
	w.set(lib.New(i), nil)
	f := func(n *node) { w.b = w.a; w.a = n }
	f(lib.New(i + 1))
	live.Churn()
	x := w.a.V + w.b.V
	lib.Calls(func() { w.swap() })
	live.Churn()
	return x + w.a.V
}

// itself is overwritten with parts of itself.
//
//go:noinline
func itself(i int) int {
	var w words
	w.set(lib.Chain(i, 4), lib.New(i))
	for w.n < 3 {
		w = words{a: w.b, b: w.a.Next, n: w.n + 1}
		if w.a.Next == nil {
			w = words{a: w.b, b: w.a, n: w.n}
		}
		live.Churn()
	}
	return w.at(true).V + w.at(false).V
}

// manyWords has more words than are promoted.
//
//go:noinline
func manyWords(i int) (sum int) {
	var a, b, c, d, e words
	for _, w := range []int{0, 1} {
		a.set(lib.New(w), e.b)
		b.set(a.b, a.a)
		c.set(b.b, a.a)
		d.set(c.a, c.b)
		e.set(d.a, d.b)
		live.Churn()
		a.swap()
		b.n += a.n + e.a.V
		c.box()
		d.list("x")
		e.v = c.v
		sum += e.v.(*node).V + d.l[1].V
	}
	if a.a != nil {
		sum += a.a.V
	}
	return sum + b.n + i
}

func round(i int) {
	n := lib.Chain(i, 4)
	// a, b = n0, n1; step: a = n1; box: v, p = n1; l = {n1, n1}
	live.Check(kinds(n) == 5*i+5+1+100+1-1+3+1+1, "kinds")
	want := map[bool]int{}
	_ = want
	gotos(i)
	labels(i)
	z := 0
	for j := range 6 {
		if (i+j)%2 == 0 {
			z += j + 1
		}
	}
	live.Check(zeroes(i) == z, "zeroes")
	live.Check(unions(i) == i+1+i+7+i+i, "unions")
	live.Check(overlapping(i) == 2*i+1+6, "overlapping")
	r, err := named(i)
	live.Churn()
	if i%2 == 0 {
		live.Check(r.V == i+2 && err.(*node).V == i, "named with a panic")
	} else {
		live.Check(r == nil && err == nil, "named")
	}
	p := param(struct{ a, b *node }{lib.New(1), lib.New(2)}, i)
	pw := 3
	if i%2 == 0 {
		pw = 4
	}
	if i%3 == 0 {
		pw = 2
	}
	live.Check(p == pw, "param")
	live.Check(captured(i) == 3*i+1, "captured")
	itself(i)
	live.Check(manyWords(i) >= i, "many words")
}

func main() { live.Main("ry_promote", round) }
