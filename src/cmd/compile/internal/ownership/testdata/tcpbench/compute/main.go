// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Exercise the same decoder on private inputs large enough to request
// parallel execution. Each worker keeps its buffer across the request.
package main

import "example.org/tcpbench/codec"

func work(done chan int, n int) {
	b := make([]byte, 4<<20)
	b[0] = byte(n)
	count := codec.Size(b, 0)
	done <- count
}

func main() {
	c := make(chan int)
	for i := range 4 {
		go work(c, i)
	}
	total := 0
	for range 4 {
		n := <-c
		total += n
	}
	if total == (16<<20)+6 {
		println("pass")
	}
}
