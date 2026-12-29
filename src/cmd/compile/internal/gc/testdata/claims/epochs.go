// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Epochs has weak pointers beside finalizers and cleanups in all orders, for objects
// that die several times, and in frames that end by Goexit or a panic.
package main

import (
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"progs/live"
)

type item struct {
	a, b int
	next *item
	self weak.Pointer[item]
}

type pair struct{ a, b int32 } // small enough for a finalizer at b

type empty struct{}

var (
	claims bool
	global struct {
		a int
		p *item
	}
	strong *item
)

//go:noinline
func newItem(a int) *item { return &item{a: a, b: ^a} }

// gone reports whether the object of w is dead, at once if there are claims.
func gone[T any](w weak.Pointer[T]) bool {
	for i := 0; w.Value() != nil; i++ {
		if claims || i == 10 {
			return false
		}
		runtime.GC()
	}
	return true
}

func wait(what string, ok func() bool) {
	for start := time.Now(); !ok(); time.Sleep(20 * time.Microsecond) {
		live.Check(time.Since(start) < 5*time.Second, what)
		if !claims {
			runtime.GC()
		}
	}
}

//go:noinline
func newPair(i int, log chan string) (a, b weak.Pointer[int32]) {
	p := &pair{int32(i), ^int32(i)}
	a, b = weak.Make(&p.a), weak.Make(&p.b)
	live.Check(a != b && a.Value() == &p.a && b.Value() == &p.b, "pair")
	runtime.AddCleanup(p, func(int) { log <- "c" }, 0)
	runtime.SetFinalizer(&p.b, func(q *int32) {
		live.Check(*q == ^int32(i) && a.Value() == nil && b.Value() == nil, "finalizer of b")
		log <- "b"
	})
	runtime.SetFinalizer(&p.a, func(q *int32) {
		live.Check(*q == int32(i) && a.Value() == nil && b.Value() == nil, "finalizer of a")
		log <- "a"
	})
	return
}

// offsets has two finalizers and a cleanup for one object.
func offsets(i int) {
	log := make(chan string, 4)
	a, b := newPair(i, log)
	live.Check(gone(a) && gone(b), "pair is dead")
	s := <-log + <-log + <-log
	live.Check(s == "abc" || s == "bac", "order of finalizers and cleanup: "+s)
	live.Check(len(log) == 0, "too many calls")
}

//go:noinline
func newKept(i int, back chan *int32) {
	p := &pair{int32(i), ^int32(i)}
	runtime.SetFinalizer(&p.a, func(q *int32) { back <- q })
	runtime.SetFinalizer(&p.b, func(q *int32) { back <- q })
}

// kept has two finalizers for one object. Each keeps it, but both run.
func kept(i int) {
	back := make(chan *int32, 2)
	newKept(i, back)
	if !claims {
		runtime.GC()
	}
	p, q := <-back, <-back
	live.Check(p != q && *p == ^*q && (*p == int32(i) || *q == int32(i)), "object of two finalizers")
	w := weak.Make(p)
	live.Check(w.Value() == p, "weak pointer after the finalizers")
	runtime.KeepAlive(q)
}

//go:noinline
func newRemoved(i int, n *atomic.Int32) weak.Pointer[item] {
	p := newItem(i)
	runtime.SetFinalizer(p, func(*item) { n.Add(100) })
	w := weak.Make(p)
	c := runtime.AddCleanup(p, func(k int32) { n.Add(k) }, 1)
	stop := runtime.AddCleanup(&p.b, func(k int32) { n.Add(k) }, 1000)
	runtime.AddCleanup(p, func(w weak.Pointer[item]) {
		if w.Value() == nil {
			n.Add(1)
		}
	}, w)
	stop.Stop()
	runtime.SetFinalizer(p, nil)
	live.Check(w.Value() == p, "value after Stop")
	c.Stop() // before p is dead: this one does not run
	runtime.KeepAlive(p)
	return w
}

// removed has an object that loses its finalizer and two of three cleanups.
func removed(i int) {
	var n atomic.Int32
	w := newRemoved(i, &n)
	live.Check(gone(w), "nil without a finalizer")
	wait("cleanups", func() bool { return n.Load() != 0 })
	time.Sleep(10 * time.Microsecond)
	live.Check(n.Load() == 1, "wrong cleanups ran")
}

//go:noinline
func late(i int) (runtime.Cleanup, weak.Pointer[item], *atomic.Int32) {
	n := new(atomic.Int32)
	p := newItem(i)
	return runtime.AddCleanup(p, func(k int32) { n.Add(k) }, 1), weak.Make(p), n
}

// stopLate stops the cleanup of an object that is dead already.
func stopLate(i int) {
	c, w, n := late(i)
	live.Check(gone(w), "dead before Stop")
	q := newItem(i) // perhaps at the same address
	v := weak.Make(q)
	c.Stop()
	live.Check(v.Value() == q && v != w, "weak pointer after a late Stop")
	wait("late cleanup", func() bool { return n.Load() == 1 })
}

// again has an object that is brought back three times and gets a finalizer each time.
func again(i int) {
	back := make(chan weak.Pointer[item], 4)
	var finalizer func(p *item)
	left := 3
	finalizer = func(p *item) {
		live.Check(p.a == i && p.b == ^i, "object in its finalizer")
		w := weak.Make(p)
		live.Check(w == weak.Make(p) && w.Value() == p, "weak pointer in the finalizer")
		if left--; left > 0 {
			runtime.SetFinalizer(p, finalizer)
		}
		back <- w
	}
	strong = newItem(i)
	strong.self = weak.Make(strong)
	first := strong.self
	runtime.SetFinalizer(strong, finalizer)
	strong = nil
	live.Check(gone(first), "nil before the first finalizer")
	all := map[weak.Pointer[item]]bool{first: true}
	for range 3 {
		w := <-back
		wait("dead after a finalizer", func() bool { return w.Value() == nil })
		live.Check(!all[w], "handle for two epochs")
		all[w] = true
	}
	live.Check(len(all) == 4, "handles")
	finalizer = nil // a cycle: the variable has the function that captures it
}

//go:noinline
func deep(w weak.Pointer[item], n int, end func()) {
	p := w.Value()
	live.Check(p != nil, "value in a frame")
	v := weak.Make(&p.b)
	defer func() { live.Check(v.Value() == &p.b, "value in a deferred function") }()
	if n == 0 {
		end()
	}
	deep(w, n-1, end)
	live.Check(v.Value() != nil && p.a != -1, "unreachable")
}

// ends leaves frames that have values of weak pointers in all ways.
func ends(i int) {
	p := newItem(i)
	w := weak.Make(p)
	var wg sync.WaitGroup
	wg.Go(func() {
		q := p
		defer func() { live.Check(q.a == i, "after Goexit") }()
		deep(weak.Make(q), 5, runtime.Goexit)
	})
	func() {
		defer func() { live.Check(recover() == "end", "recover") }()
		deep(w, 5, func() { panic("end") })
	}()
	func() {
		defer func() { live.Check(recover() != nil, "recover from a fault") }()
		deep(w, 3, func() { global.p.a = 1 })
	}()
	wg.Wait()
	live.Check(w.Value() == p, "after the ends")
	strong = p
}

// special has objects without a count of their own.
func special(i int) {
	g, ga := weak.Make(&global), weak.Make(&global.a)
	live.Check(g.Value() == &global && ga.Value() == &global.a, "global")
	e := new(empty)
	we := weak.Make(e)
	live.Check(we.Value() == e && we == weak.Make(e), "zero size")
	s := make([]empty, 3)
	live.Check(weak.Make(&s[2]).Value() == &s[2], "zero size element")
	b := []byte{byte(i), 1, 2}
	w := weak.Make(&b[2])
	live.Check(*w.Value() == 2, "byte")
	runtime.KeepAlive(b)
	x := i
	f := func() *int { x++; return &x }
	c := weak.Make(f())
	live.Check(c.Value() == &x, "captured variable")
}

// mutual has two objects with weak pointers to each other, which are no cycle.
func mutual(i int) {
	p, q := newItem(i), newItem(i+1)
	p.self, q.self = weak.Make(q), weak.Make(p)
	live.Check(p.self.Value() == q && q.self.Value() == p, "mutual")
}

func round(i int) {
	offsets(i)
	kept(i)
	removed(i)
	stopLate(i)
	again(i)
	ends(i)
	w := weak.Make(strong)
	strong = nil
	// The goroutine that ends by Goexit gives up its closure after wg.Done.
	wait("nil after frames that ended", func() bool { return w.Value() == nil })
	special(i)
	mutual(i)
}

func main() {
	w := weak.Make(newItem(0))
	claims = w.Value() == nil
	live.Main("epochs", round)
}
