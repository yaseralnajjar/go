// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Replaces checks that an atomic.Pointer gives up what it had at once when something
// else is stored in it, although another goroutine loads from another one all the time.
package main

import (
	"sync"
	"sync/atomic"
	"weak"

	"progs/live"
)

type item struct {
	a, b int
	next *item
}

type box struct {
	n    int
	slot atomic.Pointer[item]
}

//go:noinline
func newItem(a int) *item { return &item{a: a, b: ^a} }

//go:noinline
func use(p *item, a int) { live.Check(p.a == a && p.b == ^a, "wrong item") }

//go:noinline
func dead(w weak.Pointer[item], what string) { live.Check(w.Value() == nil, what) }

//go:noinline
func alive(w weak.Pointer[item], what string) { live.Check(w.Value() != nil, what) }

// fill stores a new item in s that nobody else has.
//
//go:noinline
func fill(s *atomic.Pointer[item], a int) weak.Pointer[item] {
	p := newItem(a)
	s.Store(p)
	return weak.Make(p)
}

func check(s *atomic.Pointer[item], i int) {
	w := fill(s, i)
	alive(w, "stored item")
	s.Store(nil)
	dead(w, "Store of nil")

	w = fill(s, i)
	next := fill(s, i+1)
	dead(w, "Store")

	old := s.Swap(newItem(i + 2))
	alive(next, "result of Swap")
	use(old, i+1)
	dead(next, "Swap")

	p := s.Load()
	w = weak.Make(p)
	live.Check(!s.CompareAndSwap(nil, p), "CompareAndSwap from nil")
	live.Check(s.CompareAndSwap(p, p), "CompareAndSwap with the same item")
	live.Check(s.CompareAndSwap(p, newItem(i+3)), "CompareAndSwap")
	use(p, i+2)
	dead(w, "CompareAndSwap")

	use(s.Load(), i+3)
	s.Store(nil)
}

var global atomic.Pointer[item]

func round(i int) {
	var other atomic.Pointer[item]
	other.Store(newItem(i))
	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Go(func() {
		for !stop.Load() {
			use(other.Load(), i)
		}
	})

	check(&global, i)
	check(&new(box).slot, i)
	var local atomic.Pointer[item]
	check(&local, i)

	stop.Store(true)
	wg.Wait()
}

func main() { live.Main("replaces", round) }
