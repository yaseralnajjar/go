// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_fplace has functions that make an object with paths and publish it in many ways. As
// soon as it is published, another goroutine changes it, while the function that has made
// it still runs. The object must be a member of its family before.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sync/atomic"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
)

type T struct {
	next, prev *T
	n          int
	ok         int
	in         inner
	many       [6]*T
}

type inner struct {
	p *T
	n int
}

type numbered interface{ number() int }

func (t *T) number() int { return t.n }

type G[P any] struct {
	next *G[P]
	t    *T
	v    P
}

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

var (
	shared atomic.Pointer[T]
	seen   atomic.Int64
	sum    int
	useful = true
)

//go:noinline
func publish(t *T) { shared.Store(t) }

//go:noinline
func publishAny(x numbered) { shared.Store(x.(*T)) }

//go:noinline
func publishField(p *inner) { shared.Store(p.p) }

//go:noinline
func publishAll(ts ...*T) { shared.Store(ts[len(ts)-1]) }

//go:noinline
func work(i int) {
	for range i % 300 {
		sum++
	}
}

func newT(i int, next *T) *T {
	t := &T{n: i}
	t.next = next
	return t
}

func newTwice(i int, next *T) *T {
	t := newT(i, nil)
	t.next = next
	t.in = inner{next, i}
	return t
}

type maker func(i int, a *T) *T

var makers = []struct {
	name string
	f    maker
}{
	{"call", func(i int, a *T) *T {
		t := newT(i, a)
		publish(t)
		work(i)
		return t
	}},
	{"inlined twice", func(i int, a *T) *T {
		t := newTwice(i, a)
		publish(t)
		work(i)
		return t
	}},
	{"interface", func(i int, a *T) *T {
		t := newT(i, a)
		publishAny(t)
		work(i)
		return t
	}},
	{"phi", func(i int, a *T) *T {
		var t *T
		if i%3 == 0 {
			t = &T{n: i, next: a}
		} else {
			t = &T{n: i, next: a, in: inner{a, i}}
		}
		publish(t)
		work(i)
		return t
	}},
	{"loop", func(i int, a *T) *T {
		var last *T
		for k := range 3 {
			t := &T{n: i, next: a, prev: last}
			if k == 2 {
				publish(t)
				work(i)
			}
			last = t
		}
		return last
	}},
	{"loop that carries it", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		p := a
		for k := range 4 {
			if k == 3 {
				publish(p)
				work(i)
			}
			p = t
		}
		return t
	}},
	{"defer", func(i int, a *T) (t *T) {
		defer func() {
			publish(t)
			work(i)
		}()
		t = &T{n: i, next: a}
		return t
	}},
	{"defer before the stores", func(i int, a *T) *T {
		t := new(T)
		defer work(i)
		defer publish(t)
		t.n = i
		t.next = a
		t.in = inner{a, i}
		return t
	}},
	{"closure", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		f := func() { publish(t) }
		call(f)
		work(i)
		return t
	}},
	{"closure of a variable", func(i int, a *T) *T {
		var t *T
		f := func() { publish(t) }
		t = &T{n: i, next: a}
		call(f)
		work(i)
		return t
	}},
	{"goroutine", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		go publish(t)
		work(i)
		return t
	}},
	{"channel", func(i int, a *T) *T {
		c := make(chan *T, 1)
		t := &T{n: i, next: a}
		c <- t
		publish(<-c)
		work(i)
		return t
	}},
	{"map", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		m := map[int]*T{i: t}
		publish(m[i])
		work(i)
		return t
	}},
	{"slice", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		publishAll(a, a, t)
		work(i)
		return t
	}},
	{"inner pointer", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		t.in.p = t
		publishField(&t.in)
		work(i)
		return t
	}},
	{"itself in a loop", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		for k := range t.many {
			t.many[k] = t
		}
		publish(t.many[i%len(t.many)])
		work(i)
		return t
	}},
	{"swap", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		shared.CompareAndSwap(nil, t)
		work(i)
		return t
	}},
	{"minimum", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		p, q := a, t
		if useful {
			p, q = q, p
		}
		shared.Store(p)
		work(i)
		if q == t {
			return q
		}
		return p
	}},
	{"copy", func(i int, a *T) *T {
		x := T{n: i, next: a, prev: a, in: inner{a, i}}
		t := new(T)
		*t = x
		publish(t)
		work(i)
		return t
	}},
	{"field of another new one", func(i int, a *T) *T {
		t := &T{n: i, next: a}
		u := &T{n: -1, next: t, prev: t}
		t.prev = u
		shared.Store(u.next)
		work(i)
		return t
	}},
	{"generic", func(i int, a *T) *T { return generic(i, a, "x") }},
	{"generic with pointer", func(i int, a *T) *T { return generic(i, a, a) }},
	{"select", func(i int, a *T) *T {
		c := make(chan *T, 1)
		t := &T{n: i, next: a}
		select {
		case c <- t:
		default:
		}
		select {
		case x := <-c:
			publish(x)
		default:
		}
		work(i)
		return t
	}},
	{"panic", func(i int, a *T) (t *T) {
		defer func() {
			t = recover().(*T)
		}()
		x := &T{n: i, next: a}
		publish(x)
		work(i)
		panic(x)
	}},
	{"range function", func(i int, a *T) *T {
		for t := range func(yield func(*T) bool) {
			t := &T{n: i, next: a}
			publish(t)
			yield(t)
		} {
			work(i)
			return t
		}
		return nil
	}},
}

//go:noinline
func call(f func()) { f() }

//go:noinline
func generic[P any](i int, a *T, v P) *T {
	t := &T{n: i, next: a}
	g := &G[P]{t: t, v: v}
	g.next = &G[P]{next: g, t: t, v: v}
	publish(g.next.next.t)
	work(i)
	return g.t
}

func change(rounds int, a, b *T, done chan bool) {
	for i := 1; i <= rounds; i++ {
		var t *T
		for t == nil {
			if t = shared.Swap(nil); t == nil {
				runtime.Gosched()
			}
		}
		for k := range 30 {
			t.next = b
			if k%2 == 0 {
				t.next = a
			}
			t.many[k%6] = t
			t.in.p = t.next
		}
		t.next = b
		t.in.p = nil
		clear(t.many[:])
		live.Check(t.n == i, "number")
		t = nil
		seen.Store(int64(i))
	}
	done <- true
}

func test(procs int) {
	runtime.GOMAXPROCS(procs)
	seen.Store(0)
	rounds := 1500 * len(makers)
	if procs == 1 {
		rounds /= 10
	}
	a, b := &T{ok: 77}, &T{ok: 77}
	done := make(chan bool)
	go change(rounds, a, b, done)
	for i := 1; i <= rounds; i++ {
		m := &makers[i*len(makers)/(rounds+1)]
		t := m.f(i, a)
		for seen.Load() != int64(i) {
			runtime.Gosched()
		}
		if i%10 == 0 {
			if _, fault := check(); fault != "" {
				fmt.Printf("FAIL: %s, %d threads, round %d: %s\n", m.name, procs, i, fault)
				os.Exit(1)
			}
		}
		if t.next != b || t.n != i || a.ok != 77 || b.ok != 77 {
			fmt.Printf("FAIL: %s, %d threads, round %d: wrong contents\n", m.name, procs, i)
			os.Exit(1)
		}
	}
	<-done
	live.Churn()
	live.Check(a.ok == 77 && b.ok == 77, "contents")
}

func main() {
	time.AfterFunc(100*time.Second, func() {
		fmt.Printf("FAIL: hangs, round %d\n", seen.Load())
		os.Exit(1)
	})
	test(4)
	test(1)
	fmt.Println("ok")
}
