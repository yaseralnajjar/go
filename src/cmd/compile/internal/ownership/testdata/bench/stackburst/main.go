// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const rounds = 1024

func descend(seed *int, n int) int {
	if n < 2 {
		return *seed
	}
	var frame [128]int
	frame[37] = n
	v := descend(&frame[37], n-2)
	return v + *seed + frame[37]
}

// Poll with a shallow stack between descents. A scheduler that discards
// pages on every yield will fault them in again on every iteration.
func pause(n, step int) {
	for n > 0 {
		n -= step
	}
}

func worker(done chan<- int) {
	var a [16]int
	a[9] = 42
	p := &a[9]
	total := 0
	for range rounds {
		total += descend(p, 800)
		pause(128, 1)
	}
	done <- total
}

func main() {
	done := make(chan int)
	go worker(done)
	if <-done == rounds*320842 {
		println("ok")
	}
}
