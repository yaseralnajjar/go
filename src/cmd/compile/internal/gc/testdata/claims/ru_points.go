// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Each function runs once for each point at which it can panic, with panics of
// different kinds, and the program prints a hash of what it computed. The hashes
// must be those of ordinary Go, and nothing may stay behind.
package main

import (
	"fmt"
	"iter"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	lib "progs/ru_lib"
)

type N struct {
	Next, Other *N
	V           int
	I           any
}

type W struct {
	A, B *N
	C    int
	S    string
}

type big struct {
	p [70]*N
	n int
}

type getter interface{ get() *N }

var (
	H     uint32
	count int // the panic comes when it is 0
	kind  int
	again int  // the next value of count
	quiet int  // no panics if not 0
	loud  bool // panics also in deferred functions

	G  *N
	GA atomic.Pointer[N]
	GM map[int]*N
	GS []*N
	GF func() *N
)

const kinds = 9

//go:noinline
func h(v int) { H = H*31 + uint32(v) }

//go:noinline
func fail() {
	count = again
	switch kind {
	case 0:
		panic(&N{V: 7, Next: &N{V: 8}})
	case 1:
		var p *N
		h(p.V)
	case 2:
		var s []*N
		h(s[kind].V)
	case 3:
		var m map[string]*N
		m[strings.Repeat("x", kind)] = &N{}
	case 4:
		runtime.Goexit()
	case 5:
		var v any = &N{V: 3}
		h(v.(getter2).get2())
	case 6:
		h(kind / (kind - 6))
	case 7:
		var c chan *N
		close(c)
	case 8:
		m := map[any]*N{}
		m[[]*N{{V: 1}}] = &N{V: 2}
	}
}

type getter2 interface{ get2() int }

//go:noinline
func tick() {
	if quiet == 0 {
		if count--; count == 0 {
			fail()
		}
	}
}

func hush() {
	if !loud {
		quiet++
	}
}

func unhush() {
	if !loud {
		quiet--
	}
}

//go:noinline
func mk(v int) *N {
	tick()
	n := &N{V: v}
	tick()
	return n
}

//go:noinline
func link(v int, next *N) *N {
	n := &N{V: v, Next: next}
	tick()
	return n
}

func nx(n *N) *N {
	if n == nil {
		return nil
	}
	tick()
	return n.Next
}

func ot(n *N) *N {
	tick()
	if n == nil {
		return nil
	}
	return n.Other
}

//go:noinline
func use(n *N) int {
	tick()
	if n == nil {
		return 1
	}
	return n.V
}

//go:noinline
func same(n *N) *N {
	tick()
	return n
}

//go:noinline
func (n *N) get() *N { tick(); return n.Next }

//go:noinline
func (w *W) set(n *N) { tick(); w.A = n; w.C++; tick() }

func (w *W) swap() { w.A, w.B = w.B, w.A }

//go:noinline
func (w W) both() (*N, *N) { tick(); return w.A, w.B }

func sum(n *N) (s int) {
	for i := 0; n != nil && i < 9; i++ {
		s = s*7 + n.V
		n = n.Next
	}
	return s
}

//go:noinline
func show(n *N) { h(sum(n)) }

//go:noinline
func chain(v, n int) *N {
	var l *N
	for i := range n {
		l = &N{V: v + i, Next: l}
		if i&1 == 0 {
			l.Other = &N{V: v * i}
		}
	}
	return l
}

// later is for deferred calls.
//
//go:noinline
func later(n *N) {
	hush()
	h(use(n))
	unhush()
}

func grow(n int) int {
	var a [128]int
	a[n&127] = n
	if n > 0 {
		return grow(n-1) + a[(n+1)&127]
	}
	return a[0]
}

//go:noinline
func loops(a, b *N, k int) *N {
	var p, q *N
	for i := range 4 {
		p = link(i, p)
		if i&1 == k&1 {
			p, q = q, p
		}
		if nx(q) == b {
			q = same(a)
		}
		h(use(p) + use(q))
	}
	for n := a; n != nil; n = nx(n) {
		if use(n)&1 == 0 {
			p = &N{V: use(p), Next: n}
		}
	}
	return p
}

//go:noinline
func named(a, b *N, k int) (r *N, s []*N, err any) {
	x := mk(k)
	defer func() {
		hush()
		if e := recover(); e != nil {
			r, err = x, "caught"
			h(use(x))
			s = append(s, r)
		}
		unhush()
	}()
	r = mk(1)
	s = append(s, r, a)
	r = same(b)
	x = nx(r)
	s = append(s, mk(2))
	return mk(3), append(s, mk(4)), mk(5)
}

func runNamed(a, b *N, k int) *N {
	r, s, err := named(a, b, k)
	for _, n := range s {
		show(n)
	}
	if n, ok := err.(*N); ok {
		show(n)
	}
	return r
}

//go:noinline
func deferLoop(a, b *N, k int) (r *N) {
	for i := range 3 + k&1 {
		n := link(i, a)
		defer later(n)
		defer func() {
			hush()
			if i&1 == 0 && recover() != nil {
				r = same(n)
			}
			r = link(i, r)
			unhush()
		}()
		b = nx(b)
		h(use(b))
	}
	return mk(k)
}

//go:noinline
func closures(a, b *N, k int) *N {
	p, q := mk(1), a
	f := func(n *N) *N {
		p, q = q, p
		h(use(p))
		q = link(k, n)
		return same(p)
	}
	r := f(b)
	g := func() *N { return f(f(r)) }
	r = g()
	defer func() {
		hush()
		show(p)
		show(same(q))
		unhush()
	}()
	return f(mk(6))
}

//go:noinline
func pair(w W, a [2]*N) (W, [2]*N) {
	w.set(a[1])
	a[0] = mk(w.C)
	w.swap()
	a[1] = same(w.A)
	return w, a
}

//go:noinline
func structs(a, b *N, k int) *N {
	w := W{A: a, B: mk(k)}
	var s [2]*N
	s[k&1] = b
	for range 2 {
		w, s = pair(w, s)
		h(use(s[0]))
		w.set(nx(w.A))
		w = W{A: mk(3), B: w.A, C: w.C}
	}
	x, y := w.both()
	return link(use(x), y)
}

//go:noinline
func maps(a, b *N, k int) *N {
	m := map[int]*N{1: a, 2: mk(2)}
	m[3] = link(3, m[2])
	m[1] = same(m[3])
	b = m[k&3]
	delete(m, 1)
	h(use(b))
	m[2] = nil
	GM[k] = mk(4)
	c := make(chan *N, 2)
	c <- mk(5)
	c <- m[3]
	h(use(<-c))
	for _, n := range []int{2, 3} {
		if n := m[n]; n != nil {
			h(use(n))
		}
	}
	clear(m)
	h(use(b))
	return <-c
}

//go:noinline
func slicesOf(a, b *N, k int) *N {
	l := []*N{a, mk(1)}
	l = append(l, mk(2), b)
	for i, n := range l {
		l[i] = link(use(n), a)
	}
	l = append(l[1:2], l[k&3:]...)
	copy(l, l[1:])
	n := l[same(l[0]).V&1]
	l[0], l[1] = l[1], mk(3)
	GS = append(GS, l...)
	h(use(n))
	l = slices.Insert(l, 1, mk(4))
	return l[k]
}

//go:noinline
func faces(a, b *N, k int) *N {
	var v any = mk(1)
	var g getter = mk(2)
	if k&1 == 0 {
		v, g = W{A: b, S: "x"}, a
	}
	f := g.get
	h(use(g.get()))
	switch v := v.(type) {
	case *N:
		v.I = mk(8)
		b = same(v)
	case W:
		a, b = v.both()
	}
	if k&1 == 1 { // else a.I holds a
		a.I, v = v, a.I
	}
	h(use(b))
	a = f()
	n, _ := v.(*N)
	return link(use(a), n)
}

//go:noinline
func texts(a, b *N, k int) *N {
	s := "ab" + string(rune('a'+k))
	w := &W{A: a, S: s}
	for i := range 3 {
		s += w.S + string(rune('a'+use(a)))
		w.S = s[i:]
		b = &N{V: len(s), I: s, Next: b}
		h(use(b))
	}
	bs := []byte(s)
	bs = append(bs, w.S...)
	h(use(b))
	h(len(string(bs)))
	if s, ok := b.I.(string); ok {
		h(strings.Index(s, w.S) + use(a))
	}
	return b
}

//go:noinline
func deep(a, b *N, k int) (r *N) { return rec(a, b, 5+k&1) }

//go:noinline
func rec(a, b *N, d int) (r *N) {
	x := link(d, a)
	if d == 0 {
		return mk(9)
	}
	if d%3 == 0 {
		defer func() {
			hush()
			if e := recover(); e != nil {
				h(d)
				r = same(x)
				if d == 3 {
					if n, ok := e.(*N); ok {
						e = n.Next
					}
					quiet = 0
					panic(e)
				}
			}
			unhush()
		}()
	}
	if d == 2 {
		h(grow(300))
	}
	y := rec(x, nx(b), d-1)
	h(use(y))
	return link(use(x), y)
}

//go:noinline
func irreducible(a, b *N, k int) *N {
	fuel := 5
	var p, q *N
	if k&1 == 0 {
		goto L1
	}
L0:
	p = link(use(p), b)
	if fuel--; fuel < 0 {
		return p
	}
L1:
	q, p = p, same(a)
	if use(q)&1 == 0 {
		a = nx(a)
		goto L0
	}
	q = mk(4)
	if fuel--; fuel > 0 {
		goto L1
	}
	p, b = b, q
	goto L0
}

func all(n *N) iter.Seq[*N] {
	return func(yield func(*N) bool) {
		first := link(0, n)
		defer later(first)
		for n != nil {
			m := n
			n = nx(n)
			if !yield(m) {
				return
			}
		}
	}
}

//go:noinline
func ranges(a, b *N, k int) *N {
	p := mk(1)
	for n := range all(a) {
		p = link(use(n), p)
		if use(n) == 2 {
			continue
		}
		for m := range all(b) {
			b, p = p, same(m)
			if use(m)&1 == 0 {
				break
			}
			if use(n) > 5 {
				return b
			}
		}
	}
	return p
}

//go:noinline
func rangeDefers(a, b *N, k int) (r *N) {
	for n := range all(a) {
		p := link(use(n), b)
		defer func() {
			hush()
			r = link(use(p), r)
			if k&1 == 0 && recover() != nil {
				h(3)
			}
			unhush()
		}()
		b = same(p)
	}
	return b
}

//go:noinline
func generic[T any](a T, f func(T) T, n int) (T, []T) {
	var l []T
	for range n {
		a = f(a)
		l = append(l, a)
	}
	return f(l[0]), l
}

//go:noinline
func generics(a, b *N, k int) *N {
	n, l := generic(a, same, 2)
	h(use(l[1]))
	w, m := generic(W{A: b, B: n}, func(w W) W { w.swap(); w.set(mk(k)); return w }, 3)
	h(use(m[1].A) + use(w.B))
	v, _ := generic(any(a), func(v any) any { return link(1, v.(*N)) }, 2)
	return v.(*N)
}

//go:noinline
func atomics(a, b *N, k int) *N {
	GA.Store(mk(1))
	p := GA.Swap(a)
	h(use(p))
	if GA.CompareAndSwap(a, link(2, p)) {
		p = GA.Load()
	}
	G = same(p)
	p, G = G, nil
	GA.Store(b)
	h(use(GA.Load()))
	q := GA.Swap(nil)
	return link(use(q), p)
}

//go:noinline
func bigOne(b *big, n *N) big {
	r := *b
	r.p[b.n] = n
	r.n++
	tick()
	return r
}

//go:noinline
func many(a, b *N, k int) *N {
	var x big
	for i := range 6 {
		x = bigOne(&x, link(i, a))
		h(use(x.p[i]))
	}
	x.p[1], x.p[2] = nil, x.p[1]
	y := x
	y.p[60+k] = mk(2)
	h(use(y.p[60]))
	x = bigOne(&y, b)
	return x.p[k]
}

//go:noinline
func words(a, b *N, k int) *N {
	c, d, e, f := mk(1), mk(2), mk(3), mk(4)
	g, i, j, l := link(5, c), link(6, d), link(7, e), link(8, f)
	h(use(a) + use(b))
	m, n, o, p := same(g), nx(i), nx(j), same(l)
	h(use(m) + use(n)*3 + use(o)*5 + use(p)*7)
	h(use(c) + use(d)*3 + use(e)*5 + use(f)*7)
	if k&1 == 0 {
		c, d, e, f = f, c, d, e
		h(use(g))
	}
	h(use(l) + use(j) + use(i))
	h(use(c) + use(d)*3 + use(e)*5 + use(f)*7)
	return link(use(m), []*N{c, d, e, f, m, n, o, p}[k])
}

//go:noinline
func try(f func() *N) (r *N) {
	defer func() {
		if e := recover(); e != nil {
			r, _ = e.(*N)
			h(sum(r))
		}
	}()
	return f()
}

//go:noinline
func tries(a, b *N, k int) *N {
	var p *N
	for i := range 3 {
		q := try(func() *N {
			x := link(i, p)
			p = nx(a)
			if i == 1 {
				h(a.Other.Other.V)
			}
			return same(x)
		})
		p, a = q, link(use(q), a)
	}
	return p
}

//go:noinline
func boxes(vs ...any) any {
	tick()
	for i := range vs {
		if n, ok := vs[i].(*N); ok && n != nil {
			vs[i] = n.Next
		}
	}
	return vs[len(vs)/2]
}

//go:noinline
func boxing(a, b *N, k int) *N {
	v := boxes(a, mk(1), link(2, b), k, "x"+string(rune('a'+k)))
	h(use(a))
	v = boxes(v, boxes(mk(3), a), W{A: b})
	if e, ok := v.(error); ok {
		panic(e)
	}
	n, _ := v.(*N)
	return n
}

//go:noinline
func three(a, b *N, k int) (*N, W, any) {
	return mk(1), W{A: mk(2), B: link(3, b)}, link(4, a)
}

//go:noinline
func results(a, b *N, k int) *N {
	x, y, z := three(a, b, k)
	h(use(x) + use(y.B))
	x, y, z = three(y.A, x, k)
	return link(use(z.(*N)), y.B)
}

//go:noinline
func sorts(a, b *N, k int) *N {
	l := []*N{mk(3), mk(1), b, a, mk(2)}
	sort.Slice(l, func(i, j int) bool { return use(l[i]) < use(l[j]) })
	slices.SortFunc(l, func(x, y *N) int { return use(y) - use(x) })
	i := slices.IndexFunc(l, func(n *N) bool { return use(n) == 2 })
	return same(l[max(i, 0)])
}

//go:noinline
func converts(a, b *N, k int) *N {
	l := []*N{a, mk(2), b, link(1, a)}
	x := [2]*N(l[k:])
	p := (*[2]*N)(l[k&1:])
	p[0], x[1] = x[1], same(p[1])
	h(use(x[0]) + use(l[0]))
	h(6 / (use(b) - k))
	l = l[:use(a)&3]
	return x[1]
}

//go:noinline
func faults(a, b *N, k int) *N {
	p := link(1, a)
	for range k {
		a = a.Next
		p = link(a.V, p.Next)
		b = b.Next.Next
		p.Other = b
	}
	q := p
	p = mk(3)
	p.Next = b.Next
	b.Next = nil
	h(use(q) + b.Next.V)
	return p
}

//go:noinline
func funcs(a, b *N, k int) *N {
	GF = func() *N { return same(b) }
	f := GF
	r := f()
	GF = nil
	h(use(f()) + use(r))
	defer later(mk(1))
	defer func(n *N) { later(n) }(link(2, r))
	if k > 2 {
		f = nil
	}
	r = f()
	return GF()
}

// spawn has records of defers of all kinds and a conditional defer.
//
//go:noinline
func kindsOfDefers(a, b *N, k int) (r *N) {
	defer func(n *N) { r = link(sum(n), r) }(quietly(k))
	if k&1 == 0 {
		x := mk(1)
		defer later(x)
		b = x
	}
	if k&2 == 0 {
		defer func() {
			hush()
			show(b)
			if e := recover(); e != nil {
				n, _ := e.(*N)
				r = n
			}
			unhush()
		}()
	}
	b = link(use(a), b)
	a = nx(b)
	return mk(3)
}

//go:noinline
func quietly(v int) *N { return &N{V: v} }

var cases = []struct {
	name string
	f    func(a, b *N, k int) *N
}{
	{"loops", loops},
	{"named", runNamed},
	{"deferLoop", deferLoop},
	{"closures", closures},
	{"structs", structs},
	{"maps", maps},
	{"slicesOf", slicesOf},
	{"faces", faces},
	{"texts", texts},
	{"deep", deep},
	{"irreducible", irreducible},
	{"ranges", ranges},
	{"rangeDefers", rangeDefers},
	{"generics", generics},
	{"atomics", atomics},
	{"many", many},
	{"words", words},
	{"tries", tries},
	{"boxing", boxing},
	{"results", results},
	{"sorts", sorts},
	{"converts", converts},
	{"faults", faults},
	{"funcs", funcs},
	{"kindsOfDefers", kindsOfDefers},
}

// one runs f and says whether it reached the panic.
//
//go:noinline
func one(f func(a, b *N, k int) *N, k int) {
	defer func() {
		switch e := recover().(type) {
		case nil:
		case *N:
			h(sum(e))
		case error:
			for _, c := range e.Error() {
				h(int(c))
			}
		default:
			h(5)
		}
	}()
	a, b := chain(k, 3), chain(k+4, 2+k&1)
	show(f(a, b, k))
	show(a)
	show(b)
}

func reset() {
	G, GM, GS, GF = nil, map[int]*N{}, nil, nil
	GA.Store(nil)
	quiet = 0
}

// all points of f.
func points(f func(a, b *N, k int) *N, kind1, again1 int) (n int) {
	kind = kind1
	for k := range 4 {
		for c := 1; c < 150; c++ {
			count, again = c, again1
			reset()
			if kind == 4 {
				lib.Go(func() { one(f, k) })
			} else {
				one(f, k)
			}
			h(k)
			n++
			if count > 0 && again == 0 {
				break // the point does not exist
			}
			if again > 0 && c >= 40 {
				break
			}
		}
	}
	return n
}

// want has the hashes that ordinary Go computes.
var want = []uint32{0x0ce1e55b, 0x5f17b3aa, 0x30849aef, 0x13d7a2fb, 0x51388ff2, 0x24e784dc}

func main() {
	bad, group := 0, 0
	for _, loud = range []bool{false, true} {
		for _, again := range []int{0, 1, 3, 10} {
			if again > 1 && !loud {
				continue // the same as 1
			}
			all, allRuns := uint32(0), 0
			for _, c := range cases {
				H = 0
				for kd := range kinds {
					points(c.f, kd, again)
				}
				reset()
				GM = nil
				before := lib.Live()
				H = 0
				runs := 0
				for kd := range kinds {
					runs += points(c.f, kd, again)
				}
				reset()
				GM = nil
				left := lib.Live() - before
				all = all*31 + H
				allRuns += runs
				if left > 5 || left < -5 {
					fmt.Printf("%v %d %s %d %08x LEFT %d\n", loud, again, c.name, runs, H, left)
					bad++
				}
			}
			fmt.Printf("%v %d ALL %d %08x\n", loud, again, allRuns, all)
			if all != want[group] {
				fmt.Printf("ordinary Go computes %08x\n", want[group])
				bad++
			}
			group++
		}
	}
	if bad > 0 {
		os.Exit(1)
	}
}
