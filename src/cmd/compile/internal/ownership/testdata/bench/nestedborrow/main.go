// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type counter struct {
	tag     byte
	n, step int
}

type bucket struct {
	hits     int
	counters [2]counter
}

//go:noinline
func (c *counter) add(delta *int) {
	c.n += *delta
}

//go:noinline
func advance(odd bool) int {
	var b bucket
	for i := range b.counters {
		p := &b.counters[i]
		p.step = i + 1
	}
	b.counters[0].add(&b.counters[0].step)
	b.counters[1].add(&b.counters[1].step)
	var selected *counter
	if odd {
		selected = &b.counters[1]
	} else {
		selected = &b.counters[0]
	}
	b.hits++
	return selected.n + b.hits
}

func main() {
	const count = 1_000_000
	total := 0
	for i := range count {
		total += advance(i&1 != 0)
	}
	if total == count/2*5 {
		println("ok")
	}
}
