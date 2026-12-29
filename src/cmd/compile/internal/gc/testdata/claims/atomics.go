// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Atomics checks pointers that goroutines exchange with atomic operations.
package main

import (
	"sync"
	"sync/atomic"

	"progs/live"
)

type node struct {
	v     int
	check int // -v
	next  *node
}

type config struct {
	names []string
	n     int
}

var current atomic.Pointer[node]

//go:noinline
func newNode(v int) *node { return &node{v: v, check: -v} }

// readers load a pointer while others replace it.
func readers(rounds int) {
	current.Store(newNode(0))
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for range rounds {
				p := current.Load()
				live.Check(p.v == -p.check, "loaded object")
			}
		})
	}
	wg.Go(func() {
		for i := range rounds {
			if i%2 == 0 {
				current.Store(newNode(i))
			} else {
				p := current.Swap(newNode(i))
				live.Check(p.v == -p.check, "exchanged object")
			}
		}
	})
	wg.Wait()
	current.Store(nil)
}

// A list is a stack without locks. Nodes are not used again, so a node that has
// been popped cannot come back while another goroutine still compares it.
type list struct{ head atomic.Pointer[node] }

func (l *list) push(n *node) {
	for {
		n.next = l.head.Load()
		if l.head.CompareAndSwap(n.next, n) {
			return
		}
	}
}

func (l *list) pop() *node {
	for {
		n := l.head.Load()
		if n == nil || l.head.CompareAndSwap(n, n.next) {
			return n
		}
	}
}

func stack(n int) int64 {
	var l list
	var sum atomic.Int64
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for i := range n {
				l.push(newNode(i))
				if p := l.pop(); p != nil {
					live.Check(p.v == -p.check, "popped object")
					sum.Add(int64(p.v))
				}
			}
		})
	}
	wg.Wait()
	for p := l.pop(); p != nil; p = l.pop() {
		sum.Add(int64(p.v))
	}
	return sum.Load()
}

func round(i int) {
	readers(50)
	live.Check(stack(40) == 3*40*39/2, "sum of all nodes")

	var v atomic.Value
	live.Check(v.Load() == nil, "empty value")
	v.Store(config{[]string{"a"}, i})
	old := v.Load().(config)
	v.Store(config{append(old.names, "b"), i + 1})
	last := v.Swap(config{}).(config)
	live.Churn()
	live.Check(old.names[0] == "a" && len(last.names) == 2 && last.n == i+1, "old contents of a value")

	var q atomic.Value
	a, b := newNode(i), newNode(i)
	q.Store(a)
	live.Check(!q.CompareAndSwap(b, b) && q.CompareAndSwap(a, b), "CompareAndSwap")
	a = nil
	live.Churn()
	live.Check(q.Load().(*node) == b && b.check == -i, "new contents of a value")
}

func main() { live.Main("atomics", round) }
