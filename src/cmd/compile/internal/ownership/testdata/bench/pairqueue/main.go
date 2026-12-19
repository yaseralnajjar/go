// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const pairs = 1 << 14

//go:noinline
func cell(n int) *int { return new(n) }

func send(out chan<- *int) {
	for n := range 2 * pairs {
		p := cell(n)
		out <- p
	}
}

// A suspended receive retains three old destinations, the first message
// and a new allocation. Every iteration must preserve the order of both
// channel messages and publish all three results before inspection.
func main() {
	c := make(chan *int, 1)
	go send(c)
	a, mid, b := cell(-1), cell(-1), cell(-1)
	for i := range pairs {
		a, mid, b = <-c, cell(i), <-c
		if *a != 2*i || *mid != i || *b != 2*i+1 {
			return
		}
	}
	println("ok")
}
