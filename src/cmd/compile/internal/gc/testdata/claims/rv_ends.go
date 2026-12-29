// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_ends has objects with finalizers and cleanups: finalizers that keep their
// object or set the next finalizer, chains of objects with finalizers, and
// cleanups that are stopped.
package main

import (
	"runtime"
	"sync"
	"time"

	"progs/live"
)

type item struct {
	v    int
	next *item
	name []byte
}

//go:noinline
func newItem(v int, next *item) *item { return &item{v, next, make([]byte, 100)} }

var (
	mu   sync.Mutex
	kept []*item
	ends []int
)

func wait(what string, done func() bool) {
	for i := 0; ; i++ {
		mu.Lock()
		ok := done()
		mu.Unlock()
		if ok {
			return
		}
		live.Check(i < 5000, what)
		if i > 10 {
			runtime.GC()
			time.Sleep(time.Millisecond)
		} else {
			runtime.Gosched()
		}
	}
}

// keep is a finalizer that stores its object.
func keep(p *item) {
	mu.Lock()
	defer mu.Unlock()
	kept = append(kept, p)
}

// again is a finalizer that runs three times for the same object.
func again(p *item) {
	mu.Lock()
	defer mu.Unlock()
	p.v++
	ends = append(ends, p.v)
	if len(ends) < 3 {
		runtime.SetFinalizer(p, again)
	}
}

//go:noinline
func resurrect(v int) {
	p := newItem(v, newItem(v+1, nil))
	runtime.SetFinalizer(p, keep)
}

//go:noinline
func repeat(v int) {
	runtime.SetFinalizer(newItem(v, nil), again)
}

//go:noinline
func chain(v int) {
	var p *item
	for i := range 3 {
		p = newItem(v+i, p)
		runtime.SetFinalizer(p, keep)
	}
}

//go:noinline
func cleanups(v int) {
	p := newItem(v, nil)
	q := newItem(v+1, nil)
	runtime.AddCleanup(p, func(q *item) { keep(q) }, q)
	runtime.AddCleanup(p, func(v int) { keep(newItem(v, nil)) }, v+2)
	c := runtime.AddCleanup(p, func(q *item) { live.Check(false, "stopped cleanup") }, q)
	c.Stop()
	runtime.SetFinalizer(q, nil)
	live.Churn()
	runtime.KeepAlive(p)
}

func round(i int) {
	if i%10 != 0 {
		return
	}
	resurrect(i)
	wait("finalizer", func() bool { return len(kept) == 1 })
	live.Churn()
	live.Check(kept[0].v == i && kept[0].next.v == i+1, "object that a finalizer has kept")
	kept = nil

	repeat(i)
	wait("repeated finalizer", func() bool { return len(ends) == 3 })
	live.Check(ends[2] == i+3, "repeated finalizer")
	ends = nil

	chain(i)
	wait("chain of finalizers", func() bool {
		if len(kept) > 0 && kept[len(kept)-1].next != nil {
			// The next object is still in use.
			live.Check(len(kept) < 3, "order of finalizers")
			live.Churn()
			live.Check(kept[len(kept)-1].v == i+3-len(kept), "chain")
			kept[len(kept)-1].next = nil
		}
		return len(kept) == 3
	})
	live.Churn()
	live.Check(kept[0].v == i+2 && kept[2].v == i, "chain")
	kept = nil

	cleanups(i)
	wait("cleanups", func() bool { return len(kept) == 2 })
	live.Churn()
	live.Check(kept[0].v+kept[1].v == 2*i+3, "cleanups")
	kept = nil
}

func main() { live.Main("rv_ends", round) }
