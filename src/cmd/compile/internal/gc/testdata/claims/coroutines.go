// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Coroutines checks iter.Pull. The design leaves coroutines open, so objects may
// stay behind, but the values must be right.
package main

import (
	"iter"

	"progs/live"
)

type item struct{ v int }

func items(n int) iter.Seq[*item] {
	return func(yield func(*item) bool) {
		last := &item{-1}
		defer func() { last.v-- }()
		for i := range n {
			p := &item{i}
			if !yield(p) {
				return
			}
			live.Churn()
			last = p
		}
	}
}

func round(i int) {
	next, stop := iter.Pull(items(6))
	sum := 0
	for p, ok := next(); ok; p, ok = next() {
		live.Churn()
		sum += p.v
	}
	stop()
	live.Check(sum == 15, "all values")

	next, stop = iter.Pull(items(6))
	p, _ := next()
	q, _ := next()
	stop()
	live.Churn()
	_, ok := next()
	// The deferred function has changed the item before the last one.
	live.Check(p.v == -1 && q.v == 1 && !ok, "stop")
}

func main() { live.Open("coroutines", "coroutines", round) }
