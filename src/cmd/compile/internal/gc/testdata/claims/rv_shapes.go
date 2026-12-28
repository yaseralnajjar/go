// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_shapes has functions in which pointers take unusual ways: objects that
// overwrite themselves, phis that swap, variables that are changed by closures,
// results that move to the heap, and iterators with deferred calls.
package main

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sort"
	"unsafe"

	"progs/live"
)

type item struct {
	v    int
	next *item
}

type big struct {
	a, b *item
	s    string
	l    []*item
	f    func() int
	n    [3]int
}

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func list(v, n int) *item {
	var head *item
	for i := n - 1; i >= 0; i-- {
		head = &item{v + i, head}
	}
	return head
}

//go:noinline
func text(v int) string { return fmt.Sprint("text ", v) }

//go:noinline
func newBig(v int) big {
	p := newItem(v + 2)
	return big{a: newItem(v), b: newItem(v + 1), s: text(v), l: []*item{p, newItem(v + 3)}, f: func() int { return p.v }}
}

func (b *big) ok(v int) bool {
	return b.a.v == v && b.b.v == v+1 && b.s == text(v) && b.l[0].v == v+2 && b.l[1].v == v+3 && b.f() == v+2
}

// overwrite puts objects over the ones that keep them alive.
//
//go:noinline
func overwrite(v int) int {
	h := list(v, 5)
	*h = *h.next // the source loses its only owner
	live.Churn()
	h.next = h.next.next
	h = h.next
	live.Churn()
	n := h.next
	h.next = nil
	h = n
	live.Churn()
	return h.v
}

//go:noinline
func reverse(h *item) *item {
	var r *item
	for h != nil {
		h, h.next, r = h.next, r, h
	}
	return r
}

// swap has phis that exchange their values.
//
//go:noinline
func swap(v, n int) (int, int) {
	a, b, c := newItem(v), newItem(v+1), newItem(v+2)
	for i := range n {
		a, b, c = b, c, a
		if i%3 == 2 {
			b = newItem(b.v)
			live.Churn()
		}
	}
	return a.v, b.v*1000 + c.v
}

// results keeps values of calls that return them in memory.
//
//go:noinline
func results(v, n int) int {
	var prev, cur *item
	var name string
	sum := 0
	for i := range n {
		prev, cur = cur, newBig(v+i).a
		name = newBig(v + i).s
		live.Churn()
		if prev != nil {
			sum += prev.v
		}
		sum += len(name) - len(text(v+i))
	}
	return sum + cur.v
}

// escaped has a result on the heap that a deferred function changes.
//
//go:noinline
func escaped(v int, stop bool) (p *item, err error, get func() *item) {
	get = func() *item { return p }
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("stopped: %w", x.(error))
			p = &item{v + 1, p}
		}
	}()
	p = newItem(v)
	if stop {
		panic(errors.New(text(v)))
	}
	return newItem(v + 2), nil, get
}

func items(v, n int) iter.Seq2[string, *item] {
	return func(yield func(string, *item) bool) {
		last := newItem(-1)
		defer func() { last = nil }()
		for i := range n {
			last = newItem(v + i)
			if !yield(text(i), last) {
				return
			}
		}
	}
}

// search leaves an iterator early, with deferred calls.
//
//go:noinline
func search(v, n, k int) (found *item, name string) {
	defer func() { name += found.next.next.next.a() }()
	for s, p := range items(v, n) {
		defer func() { found = &item{p.v, found} }()
		if p.v == v+k {
			live.Churn()
			return p, s
		}
	}
	return nil, ""
}

func (p *item) a() string { return text(p.v) }

// closures change variables of the function while it uses their old values.
//
//go:noinline
func closures(v int) int {
	x := newBig(v)
	old, s := x.a, x.s
	set := func(w int) { x = newBig(w) }
	set(v + 10)
	live.Churn()
	l := x.l
	func() { x.l = nil; x.a = nil }()
	live.Churn()
	return old.v + len(s) - len(text(v)) + l[1].v
}

// change gets a structure by value.
//
//go:noinline
func change(x big, v int) *item {
	p := x.a
	x.a = x.b
	x.b = p
	x.l = append(x.l[:1], x.a, x.b)
	live.Churn()
	return x.l[2]
}

type direct struct{ p *item }

func (d direct) get() int { return d.p.v }

type array [1]*item

// kinds puts values of several kinds into interfaces.
//
//go:noinline
func kinds(v int) int {
	sum := 0
	var last any
	for i, x := range []any{direct{newItem(v)}, array{newItem(v)}, newItem(v), newBig(v), []*item{newItem(v)}, text(v), newBig(v).f, v} {
		old := last
		switch x := x.(type) {
		case direct:
			sum += x.get()
			last = x
		case array:
			sum += x[0].v
			last = x[0]
		case *item:
			sum += x.v
			last = direct{x}
		case big:
			live.Check(x.ok(v), "structure in an interface")
			last = x.l
		case []*item:
			sum += x[0].v
			last = &x[0]
		case string:
			last = x[2:]
		case func() int:
			sum += x()
			last = x
		}
		live.Churn()
		if i == 6 {
			live.Check(old.(string) == text(v)[2:], "string in an interface")
		}
	}
	return sum
}

// shares has slices with common storage.
//
//go:noinline
func shares(v int) int {
	var s []*item
	for i := range 6 {
		s = append(s, newItem(v+i))
	}
	s = append(s, s...)
	t := s[2:5]
	copy(s, s[3:])
	copy(s[4:], s)
	s = append(s[:1], s[2:]...)
	live.Churn()
	s = slices.Insert(s, 3, newItem(v), t[0])
	s = slices.Delete(s, 1, 4)
	sort.Slice(s, func(i, j int) bool { return s[i].v < s[j].v })
	s = slices.CompactFunc(s, func(a, b *item) bool { return a.v == b.v })
	live.Churn()
	sum := 0
	for _, p := range s {
		sum += p.v - v
	}
	for _, p := range t {
		live.Check(p.v >= v && p.v < v+6, "part of a slice")
	}
	return sum
}

// expected is shares with numbers.
func expected() int {
	s := []int{0, 1, 2, 3, 4, 5}
	s = append(s, s...)
	t := s[2:5]
	copy(s, s[3:])
	copy(s[4:], s)
	s = append(s[:1], s[2:]...)
	s = slices.Insert(s, 3, 0, t[0])
	s = slices.Delete(s, 1, 4)
	slices.Sort(s)
	s = slices.Compact(s)
	sum := 0
	for _, v := range s {
		sum += v
	}
	return sum
}

// structures sorts and moves elements with several pointers.
//
//go:noinline
func structures(v int) {
	var s []big
	for i := range 7 {
		s = append(s, newBig(v+(i*3)%7))
	}
	sort.Slice(s, func(i, j int) bool { return s[i].a.v < s[j].a.v })
	s[2], s[3] = s[3], s[2]
	s[3], s[2] = s[2], s[3]
	first := s[0]
	s[0] = s[1]
	s[1] = first
	slices.SortStableFunc(s, func(a, b big) int { return a.a.v - b.a.v })
	m := map[string]big{}
	for i := range s {
		m[s[i].s] = s[i]
	}
	clear(s)
	n := maps.Clone(m)
	for k, x := range m {
		delete(m, k)
		live.Churn()
		live.Check(x.ok(x.a.v), "value of a map")
	}
	for i := range 7 {
		x := n[text(v+i)]
		n[text(v+i)] = big{}
		live.Check(x.ok(v+i), "value of a cloned map")
	}
}

// selects waits for several channels with values that contain pointers.
//
//go:noinline
func selects(v int) int {
	a, b, stop := make(chan big), make(chan *item, 1), make(chan struct{})
	go func() {
		defer close(stop)
		for i := range 4 {
			a <- newBig(v + i)
			b <- newItem(v + i)
		}
	}()
	sum := 0
	var last *item
	for {
		var x big
		select {
		case x = <-a:
			live.Check(x.ok(x.a.v), "value of a channel")
			last = x.b
		case p, ok := <-b:
			if ok && last != nil {
				sum += p.v + last.v*0
				last = p
			}
		case <-stop:
			for len(b) > 0 {
				sum += (<-b).v
			}
			return sum
		}
	}
}

// raw uses the functions of package unsafe for strings and slices.
//
//go:noinline
func raw(v int) string {
	b := []byte(text(v))
	s := unsafe.String(unsafe.SliceData(b), len(b))
	b = nil
	live.Churn()
	t := unsafe.Slice(unsafe.StringData(s), len(s))[2:]
	s = ""
	live.Churn()
	x := newBig(v)
	p := (*string)(unsafe.Add(unsafe.Pointer(&x), unsafe.Offsetof(x.s)))
	q := *p
	*p = ""
	x = big{}
	live.Churn()
	return string(t) + q
}

//go:noinline
func deferred(v int) (sum int) {
	p := newItem(v)
	for i := range 3 {
		defer func(q *item, s string) { sum += q.v + p.v + len(s) }(p, text(i))
		p = &item{v + i, p}
		if i == 1 {
			p.next = nil
		}
	}
	live.Churn()
	p = newItem(v)
	return 0
}

func round(i int) {
	live.Check(overwrite(i) == i+4, "overwrite")
	r := reverse(list(i, 4))
	live.Churn()
	live.Check(r.v == i+3 && r.next.next.next.v == i && r.next.next.next.next == nil, "reverse")
	for n := range 7 {
		a, bc := swap(i, n)
		live.Check(a == i+n%3 && bc == (i+(n+1)%3)*1000+i+(n+2)%3, "swap")
	}
	live.Check(results(i, 3) == 3*i+3, "results")
	p, err, get := escaped(i, false)
	live.Churn()
	live.Check(p.v == i+2 && err == nil && get() == p, "escaped result")
	found, name := search(i, 9, 3)
	live.Churn()
	live.Check(found.v == i && found.next.next.next.next.v == i+3 && name == text(3)+text(i+3), "search")
	live.Check(closures(i) == 2*i+13, "closures")
	x := newBig(i)
	p = change(x, i)
	live.Churn()
	live.Check(p.v == i && x.a.v == i && x.b.v == i+1 && x.l[0].v == i+2, "structure by value")
	live.Check(kinds(i) == 5*i+2, "kinds")
	live.Check(shares(i) == expected(), "shares")
	structures(i)
	live.Check(selects(i) == 4*i+6, "selects")
	live.Check(raw(i) == text(i)[2:]+text(i), "raw")
	live.Check(deferred(i) == 6*i+1+3*len(text(0)), "deferred")
}

func main() { live.Main("rv_shapes", round) }
