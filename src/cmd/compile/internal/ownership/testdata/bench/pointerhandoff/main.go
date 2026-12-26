// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const exchanges = 100_000

//go:noinline
func page() *[2048]uint64 {
	return new([2048]uint64)
}

func update(c chan *[2048]uint64) {
	for range exchanges {
		p := <-c
		p[2047]++
		c <- p
	}
}

func main() {
	c := make(chan *[2048]uint64)
	go update(c)
	p := page()
	c <- p
	for range exchanges - 1 {
		q := <-c
		c <- q
	}
	result := <-c
	if result[2047] == exchanges {
		println("ok")
	}
}
