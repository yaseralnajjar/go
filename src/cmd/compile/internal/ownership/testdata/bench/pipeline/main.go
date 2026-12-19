// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const messages = 50_000

func step(in <-chan uint64, out chan<- uint64, delta uint64) {
	for range messages {
		v := <-in
		out <- v + delta
	}
}

func main() {
	a := make(chan uint64)
	b := make(chan uint64)
	c := make(chan uint64)
	d := make(chan uint64)
	go step(a, b, 1)
	go step(b, c, 2)
	go step(c, d, 4)
	var sum uint64
	for i := range messages {
		a <- uint64(i)
		v := <-d
		sum += v
	}
	if sum == messages*(messages-1)/2+7*messages {
		println("ok")
	}
}
