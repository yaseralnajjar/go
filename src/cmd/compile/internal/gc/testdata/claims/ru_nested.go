// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ru_nested has nested panics, Goexit, and frames of unusual shape. It prints what
// each case did, to compare with ordinary Go.
package main

import (
	"errors"
	"fmt"
	"iter"
	"os"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"progs/live"
	lib "progs/ru_lib"
)

type item = lib.Item

// A log is what a case prints. It is an object that many frames use.
type log struct {
	b  strings.Builder
	mu sync.Mutex
}

func (l *log) add(x ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, x := range x {
		if p, ok := x.(*item); ok && p != nil {
			x = p.V
		}
		fmt.Fprint(&l.b, x, " ")
	}
}

type fault struct {
	p    *item
	text string
}

func (f *fault) Error() string { return fmt.Sprint(f.text, f.p.V) }

//go:noinline
func throw(v int, text string) *item {
	if v >= 0 {
		panic(&fault{lib.New(v), text})
	}
	return lib.New(v)
}

func grow(n int) int {
	var pad [512]byte
	pad[n&511] = 1
	if n == 0 {
		return int(pad[1])
	}
	return grow(n-1) + int(pad[n&511])
}

// Panics in deferred calls of deferred calls.

//go:noinline
func nested(l *log, v, depth int) (r *item) {
	p := lib.New(v + depth)
	defer func() {
		x := recover()
		l.add("r", depth, x, p)
		if depth > 0 {
			q := lib.New(depth)
			defer func() { l.add("d", q, p); r = q }()
			nested(l, v, depth-1)
			throw(v, "again")
		}
	}()
	q := lib.New(v)
	throw(v, "first")
	return q
}

// The value of the panic goes on through several frames.
//
//go:noinline
func rethrow(l *log, v, n int) *item {
	defer func() {
		x := recover()
		l.add(n, x)
		if n > 0 {
			panic(x)
		}
	}()
	p := lib.New(n)
	if n == 5 {
		throw(v, "value")
	}
	rethrow(l, v, n+1)
	return p
}

//go:noinline
func wrapped(l *log, v int) (err error) {
	defer func() {
		if e, ok := recover().(error); ok {
			err = fmt.Errorf("wrapped: %w", e)
		}
	}()
	s := []*item{lib.New(v)}
	lib.Use(s[v+1])
	return nil
}

// recover in a function that must not recover.
//
//go:noinline
func notRecovered(l *log, v int) {
	p := lib.New(v)
	defer func() { l.add("outer", recover(), p) }()
	defer func() {
		func() { l.add("too deep", recover()) }()
		grow(30)
		live.Churn()
	}()
	defer recover()
	q := lib.New(v)
	throw(v, "deep")
	lib.Use(q)
}

// Named results.

//go:noinline
func results(l *log, v int) (a, b *item, s []*item, err error) {
	a = lib.New(1)
	defer func() {
		if x := recover(); x != nil {
			err = x.(error)
			a, b = b, a
			s = append(s, lib.New(4), a)
		}
	}()
	b = lib.New(2)
	s = []*item{a, b, lib.New(3)}
	throw(v, "results")
	return nil, nil, nil, nil
}

//go:noinline
func resultsSet(l *log, v int) (a *item, n int) {
	defer func() { recover(); n++ }()
	defer func() {
		a.V++
		n += a.V
		throw(v, "after return")
	}()
	p := lib.New(v)
	return p, p.V
}

type wide struct {
	a [6]*item
	s string
	n [8]int
}

//go:noinline
func resultsInMemory(l *log, v int) (w wide, p *item) {
	defer func() {
		if recover() != nil {
			w.a[5] = p
			w.s += "x"
			w.a[0] = nil
		}
	}()
	for i := range w.a {
		w.a[i] = lib.New(v + i)
	}
	w.s = fmt.Sprint(v)
	p = w.a[2]
	x := resultsInMemory2(v)
	throw(x.a[1].V, "memory")
	return x, nil
}

//go:noinline
func resultsInMemory2(v int) (w wide) {
	w.a[1] = lib.New(v)
	return w
}

// More than 64 claims at the same time, and stack growth.

//go:noinline
func many(l *log, v int, n int) (sum int) {
	a0, a1, a2, a3, a4, a5, a6, a7 := lib.New(0), lib.New(1), lib.New(2), lib.New(3), lib.New(4), lib.New(5), lib.New(6), lib.New(7)
	b0, b1, b2, b3, b4, b5, b6, b7 := lib.New(0), lib.New(1), lib.New(2), lib.New(3), lib.New(4), lib.New(5), lib.New(6), lib.New(7)
	c0, c1, c2, c3, c4, c5, c6, c7 := lib.New(0), lib.New(1), lib.New(2), lib.New(3), lib.New(4), lib.New(5), lib.New(6), lib.New(7)
	d0, d1, d2, d3, d4, d5, d6, d7 := lib.New(0), lib.New(1), lib.New(2), lib.New(3), lib.New(4), lib.New(5), lib.New(6), lib.New(7)
	e0, e1, e2, e3, e4, e5, e6, e7 := lib.New(0), lib.New(1), lib.New(2), lib.New(3), lib.New(4), lib.New(5), lib.New(6), lib.New(7)
	f0, f1, f2, f3, f4, f5, f6, f7 := lib.New(0), lib.New(1), lib.New(2), lib.New(3), lib.New(4), lib.New(5), lib.New(6), lib.New(7)
	g0, g1, g2, g3, g4, g5, g6, g7 := lib.New(0), lib.New(1), lib.New(2), lib.New(3), lib.New(4), lib.New(5), lib.New(6), lib.New(7)
	h0, h1, h2, h3, h4, h5, h6, h7 := lib.New(0), lib.New(1), lib.New(2), lib.New(3), lib.New(4), lib.New(5), lib.New(6), lib.New(7)
	i0, i1, i2, i3, i4, i5, i6, i7 := lib.New(0), lib.New(1), lib.New(2), lib.New(3), lib.New(4), lib.New(5), lib.New(6), lib.New(7)
	grow(n)
	if n&1 == 0 {
		throw(v, "many")
	}
	a0, b0, c0, d0 = b0, c0, d0, a0
	sum = lib.Use(a0) + lib.Use(b0) + lib.Use(c0) + lib.Use(d0) + lib.Use(e0) + lib.Use(f0) + lib.Use(g0) + lib.Use(h0) + lib.Use(i0)
	throw(v, "many")
	sum += lib.Use(a1) + lib.Use(b1) + lib.Use(c1) + lib.Use(d1) + lib.Use(e1) + lib.Use(f1) + lib.Use(g1) + lib.Use(h1) + lib.Use(i1)
	sum += lib.Use(a2) + lib.Use(b2) + lib.Use(c2) + lib.Use(d2) + lib.Use(e2) + lib.Use(f2) + lib.Use(g2) + lib.Use(h2) + lib.Use(i2)
	sum += lib.Use(a3) + lib.Use(b3) + lib.Use(c3) + lib.Use(d3) + lib.Use(e3) + lib.Use(f3) + lib.Use(g3) + lib.Use(h3) + lib.Use(i3)
	sum += lib.Use(a4) + lib.Use(b4) + lib.Use(c4) + lib.Use(d4) + lib.Use(e4) + lib.Use(f4) + lib.Use(g4) + lib.Use(h4) + lib.Use(i4)
	sum += lib.Use(a5) + lib.Use(b5) + lib.Use(c5) + lib.Use(d5) + lib.Use(e5) + lib.Use(f5) + lib.Use(g5) + lib.Use(h5) + lib.Use(i5)
	sum += lib.Use(a6) + lib.Use(b6) + lib.Use(c6) + lib.Use(d6) + lib.Use(e6) + lib.Use(f6) + lib.Use(g6) + lib.Use(h6) + lib.Use(i6)
	sum += lib.Use(a7) + lib.Use(b7) + lib.Use(c7) + lib.Use(d7) + lib.Use(e7) + lib.Use(f7) + lib.Use(g7) + lib.Use(h7) + lib.Use(i7)
	return sum
}

// An irreducible loop.
//
//go:noinline
func jumps(l *log, v, n, stop int) (sum int) {
	p, q := lib.New(v), lib.New(n)
	i := 0
	if n&1 == 0 {
		goto second
	}
first:
	p = lib.New(p.V + 1)
	if i == stop {
		throw(v, "first")
	}
second:
	i++
	p, q = q, p
	if i&2 == 0 {
		q = &item{V: q.V, Next: p}
	}
	if i == stop+1 {
		throw(v, "second")
	}
	if i < 10 {
		if i&1 == 0 {
			goto second
		}
		goto first
	}
	return p.V + q.V
}

//go:noinline
func recursive(l *log, v, n int) *item {
	p, q := lib.New(n), []*item{lib.New(n)}
	if n%7 == 3 {
		defer func() { lib.Use(p); lib.Use(q[0]) }()
	}
	if n == 0 {
		if v&1 == 0 {
			throw(v, "bottom")
		}
		q[0] = nil
		return lib.New(q[0].V)
	}
	r := recursive(l, v, n-1)
	return lib.New(r.V + p.V + q[0].V)
}

// Goexit.

//go:noinline
func exits(l *log, v int, how int) *item {
	p := lib.New(v)
	defer func() { l.add("exits", recover(), p) }()
	defer func() {
		q := lib.New(how)
		defer func() { l.add("inner", recover(), q) }()
		if how&1 != 0 {
			throw(v, "in exit")
		}
	}()
	if how&2 != 0 {
		defer func() {
			q := lib.New(v)
			defer runtime.Goexit()
			throw(v, "exit replaces")
			lib.Use(q)
		}()
	}
	q := lib.New(v)
	runtime.Goexit()
	return q
}

// exitDuring calls Goexit while a panic runs its deferred calls, and a deferred call
// further out panics and recovers.
//
//go:noinline
func exitDuring(l *log, v int) {
	a := lib.New(v)
	defer func() { l.add("last", recover(), a) }()
	defer func() {
		b := lib.New(v)
		defer func() { l.add("second", recover(), b) }()
		throw(v, "during exit")
	}()
	defer func() {
		c := lib.New(v)
		l.add("first", c)
		runtime.Goexit()
		lib.Use(c)
	}()
	throw(v, "before exit")
}

// The second panic ends the first, and is recovered in a frame further out.
//
//go:noinline
func aborted(l *log, v int) {
	p := lib.New(v)
	defer func() { l.add("aborted", recover(), p) }()
	func() {
		q := lib.New(v)
		defer func() {
			r := lib.New(v)
			defer lib.Use(r)
			throw(lib.Use(q), "second")
		}()
		throw(v, "one")
	}()
}

// Several recoveries in the same frame, in deferred calls that are open-coded, and
// others in a loop.
//
//go:noinline
func often(l *log, v int, loop bool) (n int, last *item) {
	p := lib.New(v)
	f := func(i int) func() {
		q := lib.New(i)
		return func() {
			x := recover()
			l.add(i, x, q, p)
			last = q
			n++
			if i > 0 {
				throw(v, fmt.Sprint("again", i))
			}
		}
	}
	if loop {
		for i := range 5 {
			defer f(i)()
		}
	} else {
		defer f(0)()
		defer f(1)()
		defer f(2)()
		if p != nil {
			defer f(3)()
		}
		defer f(4)()
	}
	r := lib.New(v)
	throw(v, "often")
	return 0, r
}

func seq(l *log, v, stop int) iter.Seq2[int, *item] {
	return func(yield func(int, *item) bool) {
		p := lib.New(v)
		defer func() { l.add("seq", p) }()
		for i := range 5 {
			if i == stop {
				throw(v, "in seq")
			}
			if !yield(i, lib.New(i)) {
				return
			}
		}
	}
}

//go:noinline
func ranges(l *log, v, stop, inBody int) (r *item) {
	p := lib.New(v)
	defer func() { l.add("ranges", recover(), p, r) }()
	for i, x := range seq(l, v, stop) {
		q := lib.New(v)
		defer func() { l.add("body", q, x); r = x }()
		for j, y := range seq(l, v, -1) {
			if i == 1 && j == 1 {
				if inBody == 1 {
					throw(v, "in body")
				}
				if inBody == 2 {
					return y
				}
				break
			}
			defer func() { l.add(y) }()
		}
	}
	return p
}

// An iterator that goes on after its body panicked.
//
//go:noinline
func badSeq(l *log, v int) {
	defer func() { l.add("bad", recover()) }()
	for x := range func(yield func(*item) bool) {
		p := lib.New(v)
		func() {
			defer func() { l.add(recover()) }()
			yield(p)
		}()
		yield(lib.New(v))
	} {
		throw(x.V, "body")
	}
}

type face interface{ get(w wide) *item }

type impl struct{ p *item }

func (x impl) get(w wide) *item { throw(w.a[1].V, "impl"); return x.p }

type embeds struct {
	n int
	face
}

type embedsPtr struct{ *impl }

//go:noinline
func methods(l *log, v int) {
	w := resultsInMemory2(v)
	x := embeds{1, impl{lib.New(v)}}
	l.add(lib.Caught(func() { x.get(w) }))
	l.add(lib.Caught(func() { f := x.get; lib.Use(f(w)) }))
	l.add(lib.Caught(func() { face(embedsPtr{}).get(w) }))
	l.add(lib.Caught(func() { face((*embeds)(nil)).get(w) }))
	l.add(lib.Caught(func() { face((*impl)(nil)).get(w) }))
	l.add(lib.Caught(func() { embeds.get(x, w) }))
	l.add(lib.Caught(func() { defer x.get(w); throw(v, "before") }))
	l.add(lib.Caught(func() { reflect.ValueOf(x).Method(0) }))
}

// What the deferred functions see of the stack.
//
//go:noinline
func traces(l *log, v int) {
	p := lib.New(v)
	defer func() {
		s := string(debug.Stack())
		pcs := make([]uintptr, 50)
		n := runtime.Callers(0, pcs)
		names := 0
		for f, more := (runtime.Frame{}), true; more; {
			_ = f
			f, more = runtime.CallersFrames(pcs[:n]).Next()
			names++
			break
		}
		l.add(strings.Contains(s, "main.traces"), strings.Contains(s, "main.throw"), names, recover(), p)
	}()
	q := lib.New(v)
	throw(v, "traces")
	lib.Use(q)
}

// The error of a runtime panic is used later.
//
//go:noinline
func kept(l *log, v int) {
	get := func(f func()) (err error) {
		defer func() { err = recover().(error) }()
		f()
		return nil
	}
	var errs []error
	errs = append(errs, get(func() { var m map[string]*item; m["x"] = lib.New(v) }))
	errs = append(errs, get(func() { _ = map[any]int{[]int{v}: 1} }))
	errs = append(errs, get(func() { var x any = lib.New(v); _ = x.(fmt.Stringer) }))
	errs = append(errs, get(func() { var p *item; p.V++ }))
	errs = append(errs, get(func() { s := []int{v}; s[v+1]++ }))
	errs = append(errs, get(func() { panic(nil) }))
	errs = append(errs, get(func() { x, y := any([]int{v}), any([]int{v}); lib.Fail(-1); _ = x == y; lib.Use(nil) }))
	errs = append(errs, get(func() { throw(v, "kept") }))
	live.Churn()
	var e *fault
	l.add(errors.As(errors.Join(errs...), &e), e.p)
	for _, err := range errs {
		l.add(err)
	}
}

// Blocked goroutines whose stacks shrink while a deferred call of a panic waits.
//
//go:noinline
func waits(l *log, v int) {
	c, d := make(chan *item), make(chan *item)
	done := make(chan bool)
	go func() {
		p := lib.New(v)
		x := item{V: v, Next: lib.New(v)}
		a := [4]*item{&x, p, &x, x.Next}
		defer close(done)
		defer func() {
			grow(100)
			c <- a[v&3]
			<-d
			l.add("waits", recover(), a[v&3], p)
		}()
		y := [4]*item{&x, lib.New(v), &x}
		grow(20)
		throw(y[v&1].V, "waits")
	}()
	<-c
	runtime.GC()
	live.Churn()
	d <- lib.New(v)
	<-done
}

type caseOf struct {
	name string
	f    func(l *log, v int)
}

var cases = []caseOf{
	{"nested", func(l *log, v int) {
		l.add(lib.Caught(func() { l.add(nested(l, v, 3)) }))
		l.add(nested(l, v, 0))
	}},
	{"rethrow", func(l *log, v int) { rethrow(l, v, 0) }},
	{"wrapped", func(l *log, v int) { l.add(wrapped(l, v)) }},
	{"not recovered", notRecovered},
	{"results", func(l *log, v int) { a, b, s, err := results(l, v); live.Churn(); l.add(a, b, len(s), s[3], s[4], err) }},
	{"results after return", func(l *log, v int) { a, n := resultsSet(l, v); live.Churn(); l.add(a, n) }},
	{"results in memory", func(l *log, v int) {
		w, p := resultsInMemory(l, v)
		live.Churn()
		l.add(w.a[0], w.a[1], w.a[5], w.s, p)
	}},
	{"many", func(l *log, v int) {
		for n := range 4 {
			l.add(lib.Caught(func() { many(l, v, n*15) }))
		}
		l.add(many(l, -1, 0))
	}},
	{"jumps", func(l *log, v int) {
		for n := range 8 {
			l.add(lib.Caught(func() { l.add(jumps(l, v, n&1, n)) }))
		}
		l.add(jumps(l, v, 0, 20), jumps(l, v, 1, 20))
	}},
	{"recursive", func(l *log, v int) {
		l.add(lib.Caught(func() { recursive(l, v, 50) }))
		l.add(lib.Caught(func() { recursive(l, v, 1+v%5) }))
	}},
	{"exits", func(l *log, v int) {
		for how := range 4 {
			lib.Go(func() { lib.Use(exits(l, v, how)) })
		}
	}},
	{"exit during a panic", func(l *log, v int) { lib.Go(func() { exitDuring(l, v) }) }},
	{"aborted", aborted},
	{"often", func(l *log, v int) { n, p := often(l, v, false); l.add(n, p) }},
	{"often in a loop", func(l *log, v int) { n, p := often(l, v, true); l.add(n, p) }},
	{"ranges", func(l *log, v int) {
		for stop := range 4 {
			for body := range 3 {
				l.add(ranges(l, v, stop+1, body))
			}
		}
	}},
	{"iterator that goes on", badSeq},
	{"methods", methods},
	{"traces", traces},
	{"kept", kept},
	{"waits", waits},
	{"pull", func(l *log, v int) {
		l.add(slices.Collect(func(yield func(int) bool) {
			next, stop := iter.Pull2(seq(l, v, 2))
			defer stop()
			defer func() { l.add(recover()); yield(3) }()
			for {
				i, p, ok := next()
				if !ok || !yield(i+p.V) {
					return
				}
			}
		}))
	}},
}

func main() {
	bad := 0
	for _, c := range cases {
		run := func(v int) string {
			l := new(log)
			c.f(l, v)
			return l.b.String()
		}
		fmt.Printf("%s: %s\n", c.name, run(2))
		first := [2]string{run(2), run(3)}
		for v := range 30 {
			run(v)
		}
		before := lib.Live()
		for v := range 200 {
			if run(2+v&1) != first[v&1] {
				fmt.Printf("%s: result of round %d differs\n", c.name, v)
				bad++
			}
		}
		if left := float64(lib.Live()-before) / 200; left > 0.1 || left < -0.1 {
			fmt.Printf("%s: %.2f objects a round\n", c.name, left)
			bad++
		}
	}
	fmt.Printf("ru_nested: %d bad\n", bad)
	if bad > 0 {
		os.Exit(1)
	}
}
