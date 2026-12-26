// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const (
	warmup = 1 << 20
	rounds = 1 << 14
)

func stage(q chan int, done chan int, n int) {
	for i := range warmup {
		n += i
	}
	q <- n
	for range rounds {
		v := <-q
		q <- v + 1
	}
	last := <-q
	done <- last
}

func main() {
	a, b := make(chan int, 1), make(chan int, 1)
	c, d := make(chan int, 1), make(chan int, 1)
	done := make(chan int)
	go stage(a, done, 0)
	go stage(b, done, 1)
	go stage(c, done, 2)
	go stage(d, done, 3)
	total := 0
	for range 4 {
		total += <-done
	}
	if total == 2*warmup*(warmup-1)+6+4*rounds {
		println("ok")
	}
}
