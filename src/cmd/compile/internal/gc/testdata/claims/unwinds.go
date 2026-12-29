// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Unwinds has functions with all kinds of claims that a panic or runtime.Goexit
// ends. They must give up their claims, and each only once.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"progs/live"
)

type item struct {
	v    int
	next *item
}

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func use(p *item) int { return p.v }

// fail panics unless v is negative.
//
//go:noinline
func fail(v int) {
	if v >= 0 {
		panic(v)
	}
}

// protect reports whether f has panicked. It has no claims.
//
//go:noinline
func protect(f func()) (failed bool) {
	defer func() { failed = recover() != nil }()
	f()
	return false
}

// Shared is an object with claims that no function here owns, so it is gone if one
// of them gives up a claim too many.
var shared *item

//go:noinline
func share(v int) *item {
	if v < 0 {
		return newItem(v)
	}
	return shared
}

// Frames in the middle.

//go:noinline
func values(v int) int {
	p, q := newItem(v), share(v)
	fail(v)
	return use(p) + use(q)
}

//go:noinline
func argument(p *item, v int) int {
	fail(v)
	return use(p)
}

//go:noinline
func variable(v int) int {
	p := newItem(v)
	replace(&p, v)
	fail(v)
	return use(p)
}

//go:noinline
func replace(p **item, v int) { *p = newItem(v) }

//go:noinline
func aggregate(v int) int {
	a := [4]*item{newItem(v), share(v), nil, newItem(v)}
	fail(v)
	return use(a[v&1])
}

// loop panics in round n. Its variables get new claims in each round.
//
//go:noinline
func loop(v, n int) int {
	p, q := newItem(v), share(v)
	var list *item
	for i := range 8 {
		if i == n {
			fail(v)
		}
		if i%3 == 0 {
			p, q = q, p
		} else {
			q = &item{v: i, next: p}
		}
		list = &item{v: p.v, next: list}
		use(list)
	}
	return use(p) + use(q) + use(list)
}

// walk has a claim on the list, which is a phi, and drops it on the way.
//
//go:noinline
func walk(v, n int) int {
	list := &item{v, &item{v, &item{v, &item{v, shared}}}}
	for i := 0; list != nil && i < 4; i++ {
		if i == n {
			fail(v)
		}
		next := list.next
		list.next = nil
		list = next
	}
	return use(list)
}

//go:noinline
func merge(v int, own bool) int {
	p := shared
	if own {
		p = newItem(v)
	}
	fail(v)
	return use(p)
}

type big struct {
	a, b *item
	n    [40]int
	s    []*item
}

// bigResult returns its result in memory.
//
//go:noinline
func bigResult(v, n int) (r big) {
	r.a = newItem(v)
	if n == 0 {
		fail(v)
	}
	r.b, r.s = shared, []*item{r.a, shared}
	if n == 1 {
		fail(v)
	}
	return r
}

//go:noinline
func bigCaller(v, n int) int {
	r := bigResult(v, n)
	q := bigResult(-1, n)
	if n == 2 {
		fail(v)
	}
	return use(r.a) + use(q.s[1])
}

// Faults at an instruction and in the runtime.

//go:noinline
func null(v int) int {
	p, q := newItem(v), share(v)
	var none *item
	if v < 0 {
		none = p
	}
	p.v = none.v
	return use(p) + use(q)
}

//go:noinline
func nullAtomic(v int, n *atomic.Int64) int {
	p := newItem(v)
	n.Add(1)
	return use(p)
}

//go:noinline
func divide(v, w int) int {
	p := newItem(w)
	p.v = v / p.v
	return use(p) + use(share(v))
}

//go:noinline
func index(v, i int) int {
	s := []*item{newItem(v), shared}
	return use(s[i]) + use(s[0])
}

//go:noinline
func convert(x any) string {
	p := newItem(1)
	s := x.(fmt.Stringer)
	return s.String() + fmt.Sprint(use(p))
}

//go:noinline
func hash(v int, key any) int {
	m := map[any]*item{v: newItem(v)}
	m[key] = newItem(v)
	return len(m)
}

//go:noinline
func compare(x, y any) bool {
	p, q := &x, newItem(1)
	return *p == y && use(q) == 1
}

type text struct{ s string }

func (t text) String() string { return t.s }

//go:noinline
func closed(v int) {
	c := make(chan *item, 2)
	c <- newItem(v)
	close(c)
	c <- newItem(v)
}

//go:noinline
func size(v int) int {
	p := newItem(v)
	return len(make([]*item, v-1000000)) + use(p)
}

// Calls through the library.

//go:noinline
func library(v, n int) {
	p := newItem(v)
	f := func() { use(p); fail(v) }
	switch n {
	case 0:
		reflect.ValueOf(func(q *item, s []string) { f() }).Call([]reflect.Value{reflect.ValueOf(newItem(v)), reflect.ValueOf([]string{"x"})})
	case 1:
		s := []*item{newItem(2), newItem(1), newItem(3)}
		sort.Slice(s, func(i, j int) bool { f(); return s[i].v < s[j].v })
	case 2:
		s := []*item{newItem(2), newItem(1), newItem(3)}
		slices.SortFunc(s, func(x, y *item) int { f(); return x.v - y.v })
	case 3:
		strings.Map(func(r rune) rune { f(); return r }, "abc")
	case 4:
		new(sync.Once).Do(f)
	case 5:
		for range maps.Keys(map[string]*item{"a": p, "b": shared}) {
			f()
		}
	case 6:
		next, stop := iter.Pull(func(yield func(*item) bool) { yield(p); f() })
		defer stop()
		next()
		next()
	case 7:
		sync.OnceValue(func() *item { f(); return p })()
	}
}

type failing struct{ p *item }

func (f *failing) String() string { fail(f.p.v); return "" }

func (f *failing) MarshalText() ([]byte, error) { fail(f.p.v); return nil, nil }

// Functions with deferred calls.

//go:noinline
func own(v int) (r *item) {
	defer func() { recover() }()
	p, q := newItem(v), share(v)
	r = q
	fail(v)
	use(p)
	return newItem(use(q))
}

// captured recovers with variables in memory and in the heap.
//
//go:noinline
func captured(v int) (r *item, err error) {
	var p *item
	q := newItem(v)
	keep := func() *item { return q }
	defer func() {
		err = fmt.Errorf("%v", recover())
		r = &item{use(p) + use(keep()), p}
	}()
	p = newItem(v)
	q = shared
	fail(v)
	return nil, nil
}

//go:noinline
func through(v int) int {
	p := newItem(v)
	defer use(p)
	q := share(v)
	defer func(q *item) { p = q }(q)
	fail(v)
	return use(q)
}

// replaced panics in a deferred call, and again in the next.
//
//go:noinline
func replaced(v int) {
	p := newItem(v)
	defer func() {
		q := newItem(v)
		defer func() {
			fail(v)
			use(q)
		}()
		fail(v)
		use(p)
	}()
	r := newItem(v)
	fail(v)
	use(r)
}

// twice recovers from two panics, the second one in its exit code.
//
//go:noinline
func twice(v int) (n int) {
	defer func() { recover(); n++ }()
	p := newItem(v)
	defer func() {
		recover()
		q := newItem(v)
		n += use(p)
		fail(v)
		use(q)
	}()
	q := newItem(v)
	fail(v)
	return use(q)
}

//go:noinline
func loopOfDefers(v int) (n int) {
	defer func() { recover() }()
	for i := range 5 {
		p := newItem(i)
		defer func() { n += use(p) }()
		q := newItem(i)
		if i == 3 {
			fail(v)
		}
		use(q)
	}
	return 0
}

func numbers(yield func(*item) bool) {
	p := newItem(7)
	for i := range 4 {
		if !yield(newItem(i)) {
			return
		}
	}
	use(p)
}

// rangeFunc has a deferred call in the body of a loop over a function.
//
//go:noinline
func rangeFunc(v int) (n int) {
	r := newItem(v)
	defer func() { recover(); n += use(r) }()
	for p := range numbers {
		q := newItem(v)
		defer func() { n += use(p) }()
		if p.v == 2 {
			fail(v)
		}
		use(q)
	}
	return 0
}

// Goexit.

func goroutine(f func()) {
	done := make(chan bool)
	go func() {
		p := newItem(1)
		defer close(done)
		f()
		use(p)
	}()
	<-done
}

//go:noinline
func exit(v int) int {
	p, q := newItem(v), share(v)
	if v >= 0 {
		runtime.Goexit()
	}
	return use(p) + use(q)
}

// exitInPanic calls Goexit in a deferred call of a panic.
//
//go:noinline
func exitInPanic(v int) {
	p := newItem(v)
	defer func() {
		q := newItem(v)
		runtime.Goexit()
		use(q)
	}()
	fail(v)
	use(p)
}

// panicInExit recovers in a frame that Goexit ends, too.
//
//go:noinline
func panicInExit(v int) {
	p := newItem(v)
	defer func() { recover(); use(p) }()
	q := newItem(v)
	defer func() {
		r := newItem(v)
		fail(v)
		use(r)
	}()
	runtime.Goexit()
	use(q)
}

// Moving stacks.

//go:noinline
func grow(n int) int {
	var pad [1024]byte
	pad[n&1023] = 1
	if n == 0 {
		return int(pad[1])
	}
	return grow(n-1) + int(pad[n&1023])
}

// onStack has pointers to its frame and claims in variables, which are in memory
// because of the index.
//
//go:noinline
func onStack(v int, fault *item) int {
	x := item{v: v, next: newItem(v)}
	a := [4]*item{&x, newItem(v), shared, &x}
	if use(a[v&3]) < 0 {
		return 0
	}
	p := &x
	if v&1 == 0 {
		p = newItem(v)
	}
	grow(40)
	if fault == nil {
		return fault.v + use(p) // the frame is dead after that
	}
	fail(v)
	return use(p) + use(a[v&3])
}

// moved lets the stack grow before and after the panic.
//
//go:noinline
func moved(v int, fault *item) (n int) {
	x := item{v: v}
	a := [4]*item{&x, newItem(v), &x, shared}
	n = use(a[v&3])
	defer func() {
		grow(100)
		live.Churn()
		recover()
	}()
	grow(20)
	return onStack(v, fault)
}

func round(i int) {
	mine := &item{v: i, next: newItem(i)}
	shared = mine
	check := func(ok bool, what string) {
		live.Check(ok, what)
		live.Check(mine.v == i && mine.next.v == i && (shared == nil || shared == mine), what+": shared object")
	}
	failed := func(what string, f func()) { check(protect(f), what) }
	worked := func(what string, f func()) { check(!protect(f), what+" without a panic") }

	failed("values", func() { values(i) })
	worked("values", func() { values(-1) })
	failed("argument", func() { argument(newItem(i), i) })
	failed("variable", func() { variable(i) })
	failed("aggregate", func() { aggregate(i) })
	for n := range 8 {
		failed("loop", func() { loop(i, n) })
		if n < 4 {
			failed("walk", func() { walk(i, n) })
		}
	}
	worked("loop", func() { loop(i, 8) })
	worked("walk", func() { walk(i, 8) })
	failed("merge", func() { merge(i, i%2 == 0) })
	failed("merge", func() { merge(i, i%2 != 0) })
	for n := range 3 {
		failed("result in memory", func() { bigCaller(i, n) })
	}
	worked("result in memory", func() { bigCaller(i, 3) })

	failed("nil", func() { null(i) })
	failed("nil for an atomic operation", func() { nullAtomic(i, nil) })
	failed("division", func() { divide(i, 0) })
	failed("index", func() { index(i, i+2) })
	failed("conversion", func() { convert(newItem(i)) })
	failed("hash", func() { hash(i, []int{i}) })
	failed("comparison", func() { compare([]int{i}, []int{i}) })
	failed("hash of a struct", func() { hash(i, struct{ x any }{[]int{i}}) })
	failed("comparison of structs", func() { compare(struct{ x any }{[]int{i}}, struct{ x any }{[]int{i}}) })
	failed("nil receiver", func() { fmt.Stringer((*text)(nil)).String() })
	failed("pinner", func() { new(runtime.Pinner).Pin(i) })
	failed("closed channel", func() { closed(i) })
	failed("size", func() { size(i % 1000) })
	for n := range 8 {
		failed("library", func() { library(i, n) })
	}
	f := &failing{newItem(i)}
	check(strings.Contains(fmt.Sprint(f), "PANIC"), "fmt")
	failed("json", func() { json.Marshal(f) })
	_, err := json.Marshal(map[string]any{"a": newItem(i), "f": func() {}})
	var unsupported *json.UnsupportedTypeError
	check(errors.As(err, &unsupported), "json, unsupported type")

	r := own(i)
	live.Churn()
	check(r == shared, "own")
	r = own(-1)
	live.Churn()
	check(r.v == -1, "own without a panic")
	r, err = captured(i)
	live.Churn()
	check(r.v == 2*i && r.next.v == i && err.Error() == fmt.Sprint(i), "captured")
	failed("through", func() { through(i) })
	failed("replaced", func() { replaced(i) })
	check(twice(i) == i+1, "twice")
	check(loopOfDefers(i) == 6, "deferred calls of a loop")
	check(rangeFunc(i) == i+3, "deferred calls in a range over a function")

	goroutine(func() { exit(i) })
	goroutine(func() { protect(func() { exit(i) }) })
	goroutine(func() { exitInPanic(i) })
	goroutine(func() { panicInExit(i) })
	goroutine(func() { protect(func() { panicInExit(i) }) })
	check(true, "Goexit")

	if i%16 == 0 {
		var n, m int
		goroutine(func() { n = moved(i, nil) })
		goroutine(func() { m = moved(i, shared) })
		live.Churn()
		check(n == i && m == i, "moved stack")
	}
	shared = nil
	live.Churn()
	check(true, "last")
}

func main() { live.Main("unwinds", round) }
